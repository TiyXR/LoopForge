// This script also runs as a same-origin SharedWorker. Only GETs and the
// platform's two independent stream cursors live here. Commands stay in the UI.
const runObserverSource=typeof document==='undefined'?null:document.currentScript?.src||'/app/run-observer.js';

// Both LoopForge streams emit blank-line delimited UTF-8 frames. Fetch exposes
// Retry-After and comment heartbeats, which EventSource does not pass through.
async function readPlatformEvents(response,dispatch){
  const reader=response.body.getReader(),decoder=new TextDecoder();
  let buffer='';
  try{
    for(;;){
      const {value,done}=await reader.read();
      if(done)return;
      buffer+=decoder.decode(value,{stream:true});
      const frames=buffer.split(/\r?\n\r?\n/);
      buffer=frames.pop();
      for(const frame of frames){
        let event='message',id='';
        const data=[];
        for(const line of frame.split(/\r?\n/)){
          if(line.startsWith('id:'))id=line.slice(3).trim();
          if(line.startsWith('event:'))event=line.slice(6).trim();
          if(line.startsWith('data:'))data.push(line.slice(5).trimStart());
        }
        if(frame.startsWith(': heartbeat'))await dispatch('heartbeat');
        else if(data.length)await dispatch(event,data.join('\n'),id);
      }
    }
  }finally{reader.releaseLock()}
}

function runWaitFloor(run,host=location.hostname){
  const local=['localhost','127.0.0.1','[::1]'].includes(host);
  const build=run?.kind==='build'||run?.workflowSnapshot?.tags?.includes('long-build');
  return build?60000:local?5000:30000;
}
function runRetryDelay(header){
  if(!header)return 0;
  if(/^\d+$/.test(header))return Number(header)*1000;
  return Math.max(0,(Date.parse(header)||0)-Date.now());
}
function observedRunKey(run){
  const ec=run.executionContext||{},win=ec.windowsCodex;
  return {id:run.id,revision:run.revision,workflow:run.workflowId,project:ec.projectId,task:ec.taskId,
    binding:win?.roleSetSHA256,version:win?.workflowRevision,generation:run.executionGeneration,
    requirement:win?.requirementId,requirementRevision:win?.requirementRevision,owner:win?.ownerUserId,
    attempts:Object.fromEntries(Object.entries(run.nodes||{}).map(([key,node])=>[key,node?.attempt||0]))};
}
function matchesObservedRun(previous,run,event=false){
  if(!run||run.id!==previous.id||!run.status)return false;
  const next=observedRunKey(run);
  if(['workflow','project','task','binding','version','requirement','requirementRevision','owner'].some(key=>previous[key]&&next[key]!==previous[key]))return false;
  if(previous.revision!=null&&!(next.revision>=previous.revision))return false;
  if(previous.generation&&!(next.generation>=previous.generation))return false;
  return Object.entries(previous.attempts||{}).every(([id,attempt])=>{
    const node=run.nodes?.[id];
    if(event&&previous.version&&attempt&&node?.attempt!==attempt)return false;
    return (!node?.nodeId||node.nodeId===id)&&(!attempt||node?.attempt>=attempt);
  });
}
function runWatchFinished(run){
  return ['succeeded','failed','cancelled','canceled'].includes(run.status);
}

// Advance only over consecutive, unfiltered records from the same run. Neither
// a filtered page nor the high water mark in a snapshot proves consumption.
async function consumeRunDelta(id,cursor,head,tail,page){
  const items=[];
  const append=rows=>{
    for(const row of rows){
      if(!row||!Number.isSafeInteger(row.sequence)||row.sequence<=cursor)continue;
      if(row.sequence!==cursor+1||row.sequence>head||
         (row.runId&&row.runId!==id)||(row.context?.runId&&row.context.runId!==id))break;
      items.push(row);
      cursor=row.sequence;
    }
  };
  while(cursor<head){
    append(tail);
    if(cursor===head)break;
    const before=cursor;
    append(await page(cursor,Math.min(200,head-cursor)));
    if(cursor===before)throw new Error('Missing run records');
  }
  return {cursor,items};
}

function observeRun({id,lang,known={id},minimum=0},notify,shared){
  const base=`/api/runs/${encodeURIComponent(id)}`,headers={'X-LoopForge-Language':lang};
  const deadline=setTimeout(()=>stop('timeout'),6*60*60*1000);
  let current=known,after=0,logsAfter=0,closed=false,connection,quietTimer,retryTimer;
  let floor=Math.max(runWaitFloor(),minimum),delay=floor,latest;
  function disconnect(){
    clearTimeout(quietTimer);
    connection?.abort();
  }
  function stop(reason){
    if(closed)return;
    closed=true;
    disconnect();
    clearTimeout(deadline);
    clearTimeout(retryTimer);
    if(reason)notify({stop:reason});
  }
  function guard(){
    clearTimeout(quietTimer);
    // The existing service heartbeat arrives every 15 seconds.
    quietTimer=setTimeout(()=>connection.abort(),45000);
  }
  async function get(url,stream=false){
    if(closed)throw new Error('Stopped');
    const response=await fetch(url,{signal:connection.signal,cache:'no-store',redirect:'error',
      headers:stream?{...headers,Accept:'text/event-stream'}:headers});
    if(!response.ok)throw Object.assign(new Error('Run request failed'),{
      status:response.status,retry:runRetryDelay(response.headers.get('Retry-After'))});
    if(stream){
      if(!response.headers.get('Content-Type')?.includes('text/event-stream'))throw new Error('No stream');
      return response;
    }
    return response.json();
  }
  async function merge(run,payload){
    const batch=async(cursor,head,tail,field)=>consumeRunDelta(id,cursor,head,tail||[],async(from,limit)=>{
      const path=field==='logs'?'logs?':'telemetry?adapter=all&';
      const result=await get(`${base}/${path}after=${from}&limit=${limit}`);
      if(result.runId!==id)throw new Error('Unrelated run records');
      return result[field];
    });
    const telemetry=await batch(after,run.telemetrySequence,payload?.telemetryDelta,'events');
    const logs=await batch(logsAfter,run.logSequence,payload?.logDelta,'logs');
    if(closed)return;
    after=telemetry.cursor;
    logsAfter=logs.cursor;
    return {telemetryDelta:telemetry.items,logDelta:run.executionContext?.windowsCodex?[]:logs.items};
  }
  async function accept(run,payload){
    const terminal=runWatchFinished(run);
    // No live subscription or extra status request survives a confirmed end.
    // If history is unavailable, keep that result and disclose the gap.
    let delta;
    try{delta=await merge(run,payload)}catch(error){
      if(!terminal)throw error;
      delta={incomplete:true};
    }
    if(closed)return;
    const changed=run.revision!==current.revision;
    current=observedRunKey(run);
    floor=Math.max(floor,runWaitFloor(run));
    if(changed)delay=floor;
    latest=payload?{...run,windowsFocus:latest?.windowsFocus}:run;
    notify({run:latest,authority:!payload,...delta});
    if(terminal)stop('done');
    return changed;
  }
  async function verify(wakeRevision=0){
    const run=await get(base);
    if(!matchesObservedRun(current,run)||run.revision<wakeRevision)throw new Error('Unrelated or stale run');
    return accept(run);
  }
  function retry(error){
    disconnect();
    if(closed)return;
    if([401,403,404].includes(error.status))return stop('unavailable');
    if(!shared)return stop('manual');
    const wait=Math.max(delay,floor,error.retry||0);
    notify({retryAt:Date.now()+wait});
    // Delays beyond the observation deadline are never shortened.
    if(wait<=6*60*60*1000)retryTimer=setTimeout(check,wait);
  }
  async function check(){
    if(closed)return;
    connection=new AbortController();
    guard();
    try{
      const changed=await verify();
      if(closed)return;
      if(!changed)delay=Math.min(300000,Math.max(delay,floor)*2);
      disconnect();
      void subscribe(false);
    }catch(error){
      delay=Math.min(300000,Math.max(delay,floor)*2);
      retry(error);
    }
  }
  async function subscribe(initial){
    connection=new AbortController();
    guard();
    try{
      const response=await get(`${base}/stream?after=${after}&logsAfter=${logsAfter}`,true);
      if(initial)await verify();
      if(closed)return;
      let received=false,observed=-1;
      guard();
      await readPlatformEvents(response,async(type,data,revision)=>{
        if(closed)return;
        if(type==='heartbeat'){
          if(received)guard();
          return;
        }
        if(type!=='run')return;
        const payload=JSON.parse(data),run=payload.run;
        if(!matchesObservedRun(current,run,true)||!Number.isSafeInteger(run.revision)||String(run.revision)!==revision)return;
        received=true;
        guard();
        if(run.revision<=observed||run.revision===current.revision)return;
        observed=run.revision;
        if(runWatchFinished(run))await verify(run.revision);
        else await accept(run,payload);
      });
      retry(new Error('Disconnected'));
    }catch(error){retry(error)}
  }
  void subscribe(true);
  return {close:()=>stop(),snapshot:()=>latest};
}

if(typeof SharedWorkerGlobalScope!=='undefined'){
  const watches=new Map();
  self.onconnect=({ports:[port]})=>{
    let item;
    const release=()=>{
      if(!item)return;
      item.ports.delete(port);
      if(!item.ports.size){
        item.watch.close();
        if(watches.get(item.id)===item)watches.delete(item.id);
      }
      port.close();
      item=null;
    };
    port.addEventListener('close',release);
    port.onmessage=({data})=>{
      if(data.stop)return release();
      if(item||!data.id)return;
      item=watches.get(data.id);
      if(!item){
        const entry={id:data.id,ports:new Set()};
        entry.watch=observeRun(data,message=>{
          for(const peer of entry.ports)peer.postMessage(message);
          if(message.stop)watches.delete(entry.id);
        },true);
        watches.set(data.id,entry);
        item=entry;
      }
      item.ports.add(port);
      const run=item.watch.snapshot();
      if(run)port.postMessage({run,authority:!run.windowsFocus||run.windowsFocus.revision===run.revision});
    };
  };
}
