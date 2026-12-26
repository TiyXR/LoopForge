// The last tab closes its worker. Keep only numeric backoff metadata so
// switching views cannot bypass a server's Retry-After.
const runPauses=new Map();
function runPause(id,message){
  const key='loopforge-run-wait:'+state.currentUser?.id+':'+id;
  let value=runPauses.get(key);
  try{value=JSON.parse(localStorage.getItem(key))||value}catch{}
  if(value&&![value.retryAt,value.since,value.floor,value.delay].every(Number.isFinite))value=null;
  if(message?.retryAt&&!(value?.retryAt>message.retryAt)){
    const {since,retryAt,delay,floor}=message;
    value={since,retryAt,delay,floor};
    runPauses.set(key,value);
    try{localStorage.setItem(key,JSON.stringify(value))}catch{}
  }
  if(value&&(value.retryAt<=Date.now()||message?.run&&runWatchFinished(message.run))){
    runPauses.delete(key);
    try{localStorage.removeItem(key)}catch{}
    return null;
  }
  return value;
}
// One port per visible consumer. Browsers without shared workers can still
// read the live stream but never start separate automatic polling loops.
function watchRun(id,receive){
  const active=state.activeRun?.id===id?state.activeRun:state.issueDetailData?.run;
  const known=active?.id===id?observedRunKey(active):{id};
  const current=active?.id===id?active:state.data.runs?.find(run=>run.id===id);
  const request={id,lang:window.lfLang?.()||'zh',known,minimum:current?.status?runWaitFloor(current):0,pause:runPause(id)};
  let closed=false,confirmed=false,worker,local;
  const deliver=message=>{
    if(closed)return;
    if(message.run){
      if(!matchesObservedRun(known,message.run))return;
      if(state.activeRun?.id===id&&state.activeRun.revision>message.run.revision)return;
      Object.assign(known,observedRunKey(message.run));
      confirmed=message.authority&&runWatchFinished(message.run);
    }
    // A port attached to a shared worker may be watching another attempt.
    if(message.stop==='done'&&!confirmed)message={stop:'manual'};
    if(message.retryAt||message.run&&message.authority)runPause(id,message);
    receive(message);
    if(message.stop)close();
  };
  function close(){
    if(closed)return;
    closed=true;
    local?.close();
    if(worker){
      worker.port.postMessage({stop:true});
      worker.port.close();
    }
  }
  if(typeof SharedWorker!=='undefined'){
    try{
      worker=new SharedWorker(runObserverSource,'loopforge-runs-'+state.currentUser?.id);
      worker.port.onmessage=event=>deliver(event.data);
      worker.onerror=()=>deliver({stop:'manual'});
      worker.port.postMessage(request);
    }catch{worker=null}
  }
  if(!worker)local=observeRun(request,deliver,false);
  return {id,close};
}
function stopLiveRun(){
  state.runStream?.close();
  state.runStream=null;
  state.runWaitNotice=null;
}
function paintRunWatch(host,run){
  const message=state.runWaitNotice?.id===run.id?state.runWaitNotice.text:'';
  const active=state.runStream?.id===run.id&&!runWatchFinished(run);
  let box=host.querySelector('[data-run-watch]');
  if(!message&&!active){box?.remove();return}
  if(!box){
    box=document.createElement('div');
    box.className='run-watch';
    box.dataset.runWatch='';
    box.innerHTML='<span role="status" data-i18n-data></span><button type="button" class="button ghost small"></button>';
    host.querySelector('.run-detail-header')?.append(box);
  }
  box.querySelector('span').textContent=message;
  const button=box.querySelector('button');
  button.textContent=active?lfT('停止等待','Stop watching'):lfT('重新核对','Check again');
  button.onclick=()=>{
    if(state.selectedRun!==run.id)return;
    if(active){
      stopLiveRun();
      state.runWaitNotice={id:run.id,text:lfT('已停止等待。运行状态未确认。','Stopped watching. The run status is unconfirmed.')};
      paintRunWatch(host,run);
    }else void loadSelectedRunDetail(run.id,{manual:true});
  };
}
function applyObservedRun(message){
  const id=message.run.id,live=mergeLiveRun(id,message.run,message);
  const run=message.authority?{...message.run,telemetry:live.telemetry}:live;
  if(!message.authority&&state.activeRun?.id===id&&state.activeRun.windowsFocus?.revision>run.windowsFocus?.revision)
    run.windowsFocus=state.activeRun.windowsFocus;
  patchCachedRun(id,run);
  if(state.selectedRun===id){
    applyRunPayload(run,{list:false});
    const list=$('#runList')?.querySelector(`[data-id="${CSS.escape(id)}"]`);
    if(list){
      const st=list.querySelector('.hui-badge');
      if(st){st.outerHTML=runStatusBadgeHTML(run);hydrateRunIcons(list)}
      const p=runProgress(run),bar=list.querySelector('.run-progress i');
      if(bar){bar.style.width=p.pct+'%';bar.parentElement.className=`run-progress tone-${runStatusTone(run)}`}
      const text=list.querySelector('.run-progress-text');
      if(text)text.textContent=`${p.done}/${p.total}`;
    }
  }
  if(state.drawerOpen&&state.issueDetailData?.run?.id===id){
    state.issueDetailData.run=run;
    if(state.issueDetailTab!=='clarify'||!issueClarifying(state.issueDetailData.issue?.id))renderIssueDetailTab();
  }
  if(runWatchFinished(run)){refreshWorkflowMetrics();renderRuns()}
}
function startLiveRun(id,opening=false){
  if(state.runStream?.id===id)return state.runStream.ready;
  stopLiveRun();
  let resolve;
  const ready=new Promise(done=>{resolve=done});
  const subscription=watchRun(id,message=>{
    if(state.runStream!==subscription)return;
    const {run,stop,retryAt,incomplete}=message;
    if(run){
      const first=opening&&state.activeRun?.id!==id;
      state.runWaitNotice=incomplete?{id,text:lfT('终态已确认，部分轨迹或日志缺失。','Final status confirmed. Some trace or log entries are missing.')}:null;
      applyObservedRun(message);
      if(first)void loadRunMachineMetadata(run).then(()=>{
        if(state.activeRun?.id===id&&state.selectedRun===id){
          const chip=$('#runDetail [data-run-execution-chip]');
          if(chip)chip.outerHTML=runExecutionChipHTML(state.activeRun);
        }
      });
      resolve();
    }
    if(stop){
      state.runStream=null;
      resolve();
    }
    if(retryAt||stop&&stop!=='done'){
      const text=retryAt?lfT('连接中断，将按退避间隔核对。','Disconnected. Waiting before checking again.'):
        stop==='timeout'?lfT('等待超时，尚未确认退出。','Watch timed out. Exit is unconfirmed.'):
        stop==='manual'?lfT('无法自动恢复连接，请手动核对状态。','Automatic recovery unavailable. Check status manually.'):
        lfT('无法核对该运行，请检查访问权限与运行编号。','Cannot verify this run. Check access and the run ID.');
      state.runWaitNotice={id,text};
      if(state.selectedRun===id&&!state.activeRun)renderRunLoadState(id,text);
      if(state.drawerOpen&&state.issueDetailData?.run?.id===id){
        const status=$('#issueDetailStatus');
        if(status)status.textContent=text;
      }
    }
    if(state.selectedRun===id&&state.activeRun?.id===id)paintRunWatch($('#runDetail'),state.activeRun);
  });
  const release=subscription.close;
  subscription.close=()=>{release();resolve()};
  subscription.ready=ready;
  state.runStream=subscription;
  return ready;
}

// Follow the oldest queued run. A change at the head refreshes the list,
// without a timer per tab or a persistent stream for every row.
let queuedRunWatch=null;
function queuedRunListVisible(){return !document.hidden&&activeViewName()==='runs'&&$('#runsListSection')?.hidden===false}
function stopQueuedRunRefresh(){queuedRunWatch?.close();queuedRunWatch=null}
function syncQueuedRunRefresh(){
  const next=queuedRunListVisible()&&scopedRuns(sopRuns(state.data.runs)).findLast(r=>r.status==='queued');
  if(queuedRunWatch?.id===next?.id)return;
  stopQueuedRunRefresh();
  if(!next)return;
  const watch=watchRun(next.id,({run,stop})=>{
    if(watch!==queuedRunWatch)return;
    if(run&&run.status!=='queued'){
      stopQueuedRunRefresh();
      patchCachedRun(next.id,run);
      renderRuns();
      void refreshRuns(true,true);
    }else if(stop){
      stopQueuedRunRefresh();
      toast(lfT('排队状态未确认，请刷新运行列表。','Queue status unconfirmed. Refresh the run list.'));
    }
  });
  queuedRunWatch=watch;
}
document.addEventListener('visibilitychange',syncQueuedRunRefresh);
window.addEventListener('pagehide',()=>{stopQueuedRunRefresh();stopLiveRun()});
window.addEventListener('pageshow',event=>{
  if(!event.persisted)return;
  syncQueuedRunRefresh();
  if(state.selectedRun&&activeViewName()==='runs')void loadSelectedRunDetail(state.selectedRun);
});
