// This script also runs as a same-origin SharedWorker. Only GETs, HEAD
// coordination and stream cursors live here. Commands stay in the UI.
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
    pending:Object.keys(run.nodes||{}).filter(key=>run.nodes[key]?.status==='pending'),
    attempts:Object.fromEntries(Object.entries(run.nodes||{}).map(([key,node])=>[key,node?.attempt||0]))};
}
function matchesObservedRun(previous,run){
  if(!run||run.id!==previous.id||!run.status)return false;
  const next=observedRunKey(run);
  if(['workflow','project','task','binding','version','requirement','requirementRevision','owner'].some(key=>previous[key]&&next[key]!==previous[key]))return false;
  if(previous.revision!=null&&!(next.revision>=previous.revision))return false;
  if(previous.generation&&!(next.generation>=previous.generation))return false;
  return Object.entries(previous.attempts||{}).every(([id,attempt])=>{
    const node=run.nodes?.[id];
    if(node?.nodeId&&node.nodeId!==id)return false;
    if(!previous.version)return !attempt||node?.attempt>=attempt;
    // Windows leaves the last attempt on a pending step until it starts.
    // Apply the same fence to events, detail reads and late worker ports.
    if(!previous.pending?.includes(id))return node?.attempt===attempt;
    if(node?.attempt===attempt)return !['running','succeeded'].includes(node.status);
    return node?.attempt===attempt+1&&
      ['running','succeeded','failed','cancelled','canceled'].includes(node.status);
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

function observeRun({id,lang,known={id},minimum=0,pause},notify,shared){
  const base=`/api/runs/${encodeURIComponent(id)}`,headers={'X-LoopForge-Language':lang};
  const deadline=setTimeout(()=>stop('timeout'),6*60*60*1000);
  let current=known,after=0,logsAfter=0,closed=false,connection,quietTimer,retryTimer;
  let floor=Math.max(runWaitFloor(),minimum,pause?.floor||0),delay=Math.max(floor,pause?.delay||0),latest;
  let windowEnd=0,watermark=known.revision||0,advanced=[],follower=false,connected=false,waiting;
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
      headers:stream?{...headers,Accept:'text/event-stream','X-LoopForge-Watch':'1'}:headers});
    if(stream&&response.headers.get('X-LoopForge-Run-Observer')==='follower')follower=true;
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
  async function accept(run,payload,record){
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
    watermark=Math.max(watermark,run.revision||0);
    current=observedRunKey(run);
    floor=Math.max(floor,runWaitFloor(run));
    if(changed)delay=floor;
    else if(record)delay=Math.min(300000,Math.max(delay,floor)*2);
    if(record){
      await record(0,terminal);
      if(closed)return;
    }
    latest=payload?{...run,windowsFocus:latest?.windowsFocus}:run;
    notify({run:latest,authority:!payload,...delta});
    if(terminal)stop('done');
    return changed;
  }
  async function verify(record){
    const run=await get(base);
    const matches=matchesObservedRun(current,run);
    // A newer attempt cannot resolve this watch. Leave the last verified
    // snapshot in place until the user explicitly opens the latest detail.
    if(!matches&&current.version&&run?.id===id&&run.revision>=watermark&&
       Object.entries(current.attempts).some(([key,n])=>run.nodes?.[key]?.attempt>n)){
      if(record){
        delay=Math.min(300000,delay*2);
        await record(0);
      }
      return stop('manual');
    }
    if(!matches||watermark&&!(run.revision>=watermark)||
       advanced.some(([key,attempt])=>run.nodes?.[key]?.attempt!==attempt+1))throw new Error('Unrelated or stale run');
    advanced=[];
    return accept(run,null,record);
  }
  function schedule(since,until){
    clearTimeout(retryTimer);
    const retryAt=Math.max(since+delay,since+floor,until,windowEnd);
    waiting={since,retryAt,delay,floor};
    notify(waiting);
    if(!shared||follower)return stop('manual');
    const wait=retryAt-Date.now();
    if(wait<=6*60*60*1000)retryTimer=setTimeout(()=>{
      waiting=null;
      // A cold retry is automatic too. Consult the coordinator before
      // retrying either a rejected stream or a failed detail read.
      void check();
    },Math.max(0,wait));
  }
  function raiseFloor(minimum){
    if(!(minimum>floor))return;
    floor=minimum;
    delay=Math.max(floor,delay);
    if(waiting)schedule(waiting.since,waiting.retryAt);
  }
  function coordinate(extra={}){
    return fetch(base+'/wait',{method:'HEAD',signal:connection.signal,cache:'no-store',redirect:'error',
      headers:{...headers,'X-LoopForge-Wait-Ms':String(Math.min(300000,Math.max(floor,delay))),...extra}});
  }
  // Publish the local pause first. If the coordinator is unreachable, a
  // reopened tab must still observe the service's deadline.
  async function recordBackoff(claim,wait,terminal=false){
    const since=Date.now();
    if(!terminal)notify({since,retryAt:since+wait,delay,floor});
    try{
      const receipt=await coordinate({'X-LoopForge-Wait-Claim':claim,'X-LoopForge-Backoff-Ms':String(wait)});
      const limit=runRetryDelay(receipt.headers.get('Retry-After'));
      if(closed)return;
      if(limit>wait&&!terminal)notify({since:Date.now(),retryAt:Date.now()+limit,delay,floor});
      if(!receipt.ok||receipt.headers.get('X-LoopForge-Run-Observer')!=='recorded')throw new Error('Unconfirmed recovery');
      windowEnd=Date.now()+Math.max(wait,limit);
      if(limit&&!terminal)stop('manual');
    }catch{
      if(!terminal)stop('manual');
    }
  }
  async function retry(error){
    if(closed)return;
    if(!latest&&!minimum)delay=Math.max(60000,delay);
    if(error.retry&&!error.coordinated)await recordBackoff('',Math.max(delay,error.retry));
    disconnect();
    if(closed)return;
    if([401,403,404].includes(error.status))return stop('unavailable');
    const since=Date.now();
    schedule(since,since+(error.retry||0));
  }
  function openStream(){
    return get(`${base}/stream?after=${after}&logsAfter=${logsAfter}`,true);
  }
  async function recover(){
    let duration=Math.min(300000,Math.max(floor,delay));
    let claim;
    try{
      const slot=await coordinate();
      if(closed)return;
      if(!slot.ok)throw Object.assign(new Error('Observer unavailable'),{
        status:slot.status,retry:runRetryDelay(slot.headers.get('Retry-After')),coordinated:true});
      claim=slot.headers.get('X-LoopForge-Wait-Claim');
      if(!claim||slot.headers.get('X-LoopForge-Run-Observer')!=='leader')return stop('manual');
      const inherited=Number(slot.headers.get('X-LoopForge-Wait-Ms'));
      if(inherited>duration&&inherited<=300000)duration=delay=inherited;
      let stream;
      if(!connected){
        // Subscribe before the first read. If streaming is unavailable,
        // use this same reservation for one authoritative check.
        stream=null;
        try{stream=await openStream()}
        catch(error){
          if(closed||follower||error.retry||[401,403,404,429].includes(error.status))throw error;
        }
        connected=true;
      }
      await verify(record);
      return stream;
    }catch(error){
      delay=Math.min(300000,Math.max(delay,floor)*2);
      if(claim&&!closed){
        error.coordinated=true;
        await record(error.retry||0);
      }
      throw error;
    }
    // Only the holder can replace the in-flight reservation. HEAD sends
    // timing to the coordinator, never a retry of a rate-limited detail GET.
    function record(retry,terminal=false){
      return recordBackoff(claim,Math.max(duration,delay,floor,retry),terminal);
    }
  }
  async function check(){
    if(closed)return;
    connection=new AbortController();
    guard();
    try{
      const stream=await recover();
      if(closed)return;
      if(stream===null)return retry(new Error('Stream unavailable'));
      if(!stream)disconnect();
      void subscribe(false,stream);
    }catch(error){retry(error)}
  }
  async function subscribe(initial,stream){
    if(!stream)connection=new AbortController();
    guard();
    try{
      const response=stream||await openStream();
      connected=true;
      if(initial)await verify();
      if(closed)return;
      let received=false;
      guard();
      await readPlatformEvents(response,async(type,data,revision)=>{
        if(closed)return;
        if(type==='heartbeat'){
          if(received)guard();
          return;
        }
        if(type!=='run')return;
        const payload=JSON.parse(data),run=payload.run;
        if(!matchesObservedRun(current,run)||!Number.isSafeInteger(run.revision)||String(run.revision)!==revision)return;
        received=true;
        guard();
        if(run.revision<=watermark)return;
        watermark=run.revision;
        advanced=current.version?Object.entries(current.attempts||{}).filter(([key,n])=>run.nodes[key].attempt!==n):[];
        if(runWatchFinished(run)||advanced.length)await verify();
        else await accept(run,payload);
      });
      retry(new Error('Disconnected'));
    }catch(error){retry(error)}
  }
  if(pause)queueMicrotask(()=>{if(!closed)schedule(pause.since,pause.retryAt)});
  else void subscribe(true);
  return {close:()=>stop(),snapshot:()=>latest,waiting:()=>waiting,raiseFloor};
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
      item.watch.raiseFloor(data.minimum);
      item.ports.add(port);
      const run=item.watch.snapshot();
      if(run)port.postMessage({run,authority:!run.windowsFocus||run.windowsFocus.revision===run.revision});
      const waiting=item.watch.waiting();
      if(waiting)port.postMessage(waiting);
    };
  };
}
