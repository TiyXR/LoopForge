import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import vm from 'node:vm';

const source=await readFile(new URL('../../web/app/run-observer.js',import.meta.url),'utf8');
const flush=()=>new Promise(resolve=>setImmediate(resolve));
const run=(revision=20,status='running')=>({
  id:'tracked',revision,status,workflowId:'wf',
  executionContext:{projectId:'p',taskId:'t',windowsCodex:{workflowRevision:3,requirementId:'req',requirementRevision:2}},
  nodes:{dev:{nodeId:'dev',status,attempt:2}},telemetrySequence:0,logSequence:0
});
const rows=(from,count)=>Array.from({length:count},(_,i)=>({sequence:from+i,runId:'tracked',nodeId:'dev'}));

// Run the production SharedWorker, including its parser, stream cancellation,
// port lifecycle and status reads. All inputs stay in this process.
function fixture({host='127.0.0.1',initial=run()}={}){
  const timers=new Map(),calls=[],streams=[];
  let now=0,serial=0;
  const state={run:initial};
  const time=class extends Date {static now(){return now}};
  const later=(fn,ms)=>{timers.set(++serial,{fn,at:now+ms});return serial};
  const tick=async ms=>{
    const end=now+ms;
    for(;;){
      const next=[...timers.entries()].sort((a,b)=>a[1].at-b[1].at)[0];
      if(!next||next[1].at>end)break;
      timers.delete(next[0]);
      now=next[1].at;
      next[1].fn();
      await flush();
    }
    now=end;
  };
  const fetch=async(path,{signal,headers,method='GET'})=>{
    const url=new URL(path,'http://example.test/');
    calls.push({method,path:url.pathname,params:url.searchParams,at:now});
    if(method==='HEAD'){
      assert.equal(url.pathname,'/api/runs/tracked/wait');
      const duration=Number(headers['X-LoopForge-Wait-Ms']);
      assert.ok(duration>=5000&&duration<=300000);
      const claim=headers['X-LoopForge-Wait-Claim'];
      const backoff=Number(headers['X-LoopForge-Backoff-Ms']||0);
      if(claim&&state.loseReceipt)throw new Error('No coordinator');
      const elected=state.elect?.(now,duration,claim,backoff)||(backoff?'recorded':'leader');
      return new Response(null,{status:204,headers:{'X-LoopForge-Run-Observer':elected,
        'X-LoopForge-Wait-Claim':'1','X-LoopForge-Wait-Ms':String(state.inherited||duration)}});
    }
    if(url.pathname.endsWith('/stream')){
      assert.equal(headers['X-LoopForge-Watch'],'1');
      if(state.streamFailure)return state.streamFailure();
      let stream;
      const body=new ReadableStream({start(controller){stream=controller}});
      const write=frame=>stream.enqueue(new TextEncoder().encode(frame));
      const emit=(value,delta={},id=value.revision)=>write(`id: ${id}\nevent: run\ndata: ${JSON.stringify({run:value,...delta})}\n\n`);
      signal.addEventListener('abort',()=>{try{stream.close()}catch{}},{once:true});
      streams.push({signal,write,emit,end:()=>stream.close(),params:url.searchParams});
      return new Response(body,{headers:{'content-type':'text/event-stream; charset=utf-8','X-LoopForge-Run-Observer':state.role||'leader'}});
    }
    if(url.pathname==='/api/runs/tracked')return state.statusFailure?state.statusFailure(signal):Response.json(state.run);
    if(state.pageFailure)return state.pageFailure();
    const key=url.pathname.endsWith('/logs')?'logs':'events';
    const count=Number(url.searchParams.get('limit')),after=Number(url.searchParams.get('after'));
    return Response.json({runId:'tracked',[key]:rows(after+1,count)});
  };
  const context={self:{},location:{hostname:host},SharedWorkerGlobalScope:class {},AbortController,TextDecoder,Date:time,
    fetch,queueMicrotask,setTimeout:later,clearTimeout:key=>timers.delete(key)};
  vm.runInNewContext(source,context);
  const attach=(options={})=>{
    const messages=[];
    const port={postMessage:msg=>messages.push(structuredClone(msg)),addEventListener(){},close(){}};
    context.self.onconnect({ports:[port]});
    port.onmessage({data:{id:'tracked',lang:'zh',...options}});
    return {messages,detach:()=>port.onmessage({data:{stop:true}})};
  };
  const checks=()=>calls.filter(c=>c.path==='/api/runs/tracked').map(c=>c.at);
  return {attach,calls,checks,timers,streams,state,tick,context};
}

test('subscribe before checking, ignore duplicate or mismatched events and verify a terminal wake-up once',async()=>{
  const f=fixture(),a=f.attach(),b=f.attach();
  await flush();
  const stream=f.streams[0];
  assert.deepEqual(f.calls.map(c=>c.path),['/api/runs/tracked/stream','/api/runs/tracked']);
  assert.equal(f.streams.length,1);
  for(let i=0;i<6;i++){
    if(!i)stream.emit(run());
    stream.write(': heartbeat\n\n');
    await flush();
    await f.tick(15000);
  }
  assert.deepEqual(f.checks(),[0]);
  const final=run(22,'succeeded'),ec=final.executionContext;
  for(const invalid of [
    {...final,id:'other'},run(19,'succeeded'),{...final,executionContext:{...ec,taskId:'else'}},
    {...final,executionContext:{...ec,windowsCodex:{workflowRevision:2}}},
    {...final,executionContext:{...ec,windowsCodex:{...ec.windowsCodex,requirementRevision:1}}},
    {...final,nodes:{dev:{attempt:1}}},{...final,nodes:{dev:{attempt:3}}},{...final,nodes:{dev:{nodeId:'another',attempt:2}}}
  ])stream.emit(invalid);
  stream.emit(final,{},1);
  stream.emit(run(21));
  stream.emit(run(21));
  await flush();
  assert.deepEqual(a.messages.map(m=>m.run?.revision),[20,21]);
  assert.deepEqual(f.checks(),[0]);
  f.state.run=run(23,'failed');
  stream.emit(final);
  stream.emit(final);
  await flush();
  assert.deepEqual(f.checks(),[0,90000]);
  for(const port of [a,b]){
    assert.equal(port.messages.at(-2).run.status,'failed');
    assert.equal(port.messages.at(-1).stop,'done');
  }
  assert.ok(stream.signal.aborted);
  assert.equal(f.timers.size,0);
  assert.ok(f.calls.every(c=>c.method==='GET'));
});

for(const path of ['initial','event','disconnect']){
  test('a different Windows attempt cannot complete the observed attempt on '+path,async()=>{
    const f=fixture(),later=run(24,'succeeded');
    later.nodes.dev.attempt=4;
    const known=f.context.observedRunKey(run());
    if(path==='initial')f.state.run=later;
    const a=f.attach({known});
    await flush();
    if(path!=='initial'){
      f.state.run=later;
      if(path==='event')f.streams[0].emit(run(22,'failed'));
      else f.streams[0].end();
      await flush();
      if(path==='disconnect')await f.tick(5000);
    }
    assert.equal(a.messages.some(m=>m.run?.revision===24||m.stop==='done'),false);
    assert.equal(a.messages.at(-1).stop,'manual');
    assert.equal(f.timers.size,0);
    assert.ok(f.streams.every(stream=>stream.signal.aborted));
  });
}

test('pending attempt zero only advances one step and needs confirmation even after a disconnect',async()=>{
  const initial=run();
  initial.nodes.dev={nodeId:'dev',status:'pending',attempt:0};
  const f=fixture({initial}),a=f.attach();
  await flush();
  const later=run(22,'succeeded');
  f.streams[0].emit(later);
  await flush();
  assert.deepEqual(f.checks(),[0]);
  const first=run(21);
  first.nodes.dev.attempt=1;
  f.streams[0].emit(first);
  await flush();
  assert.deepEqual(f.checks(),[0,0]);
  assert.equal(a.messages.at(-1).retryAt,5000);
  f.state.run={...first,revision:22};
  await f.tick(5000);
  assert.equal(a.messages.at(-1).run.nodes.dev.attempt,1);
  assert.equal(a.messages.at(-1).authority,true);
  a.detach();
});

test('a valid Windows retry can be confirmed by recovery and ordinary workflow retries still advance',async()=>{
  for(const windows of [true,false]){
    const initial=run(),later=run(22,'succeeded');
    if(windows)initial.nodes.dev={nodeId:'dev',status:'pending',attempt:1};
    else{
      delete initial.executionContext.windowsCodex;
      delete later.executionContext.windowsCodex;
      later.nodes.dev.attempt=3;
    }
    const f=fixture({initial}),a=f.attach();
    await flush();
    f.state.run=later;
    f.streams[0].end();
    await flush();
    await f.tick(5000);
    assert.equal(a.messages.at(-2).run.revision,22);
    assert.equal(a.messages.at(-1).stop,'done');
  }
});

test('stream rejection shares the actual Retry-After header across a late tab and the original observer',async()=>{
  const f=fixture();
  f.state.streamFailure=()=>new Response('',{status:429,headers:{'Retry-After':'90'}});
  const original=f.attach();
  await flush();
  await f.tick(30000);
  const late=f.attach();
  original.detach();
  await f.tick(59999);
  assert.deepEqual(f.checks(),[]);
  assert.equal(f.calls.filter(c=>c.method==='GET').length,1);
  f.state.streamFailure=null;
  f.state.run=run(24,'failed');
  await f.tick(1);
  assert.deepEqual(f.checks(),[90000]);
  assert.equal(f.calls.filter(c=>c.method==='GET').at(-2).path,'/api/runs/tracked/stream');
  assert.equal(late.messages.at(-2).run.status,'failed');
  assert.equal(late.messages.at(-1).stop,'done');
  assert.equal(f.timers.size,0);
});

test('a wake-up ahead of storage waits for the original run and cannot report the hinted result',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  f.streams[0].emit(run(23,'succeeded'));
  await flush();
  assert.equal(a.messages.filter(m=>m.run?.status==='succeeded').length,0);
  assert.equal(a.messages.at(-1).retryAt,5000);
  f.state.run=run(21,'failed');
  await f.tick(5000);
  assert.equal(a.messages.at(-1).retryAt,15000);
  assert.equal(a.messages.filter(m=>m.run?.status==='failed').length,0);
  f.state.run=run(24,'cancelled');
  await f.tick(10000);
  assert.equal(a.messages.at(-2).run.status,'cancelled');
  assert.equal(a.messages.at(-1).stop,'done');
  assert.equal(f.timers.size,0);
});

test('a run finished before opening needs one authoritative read, even with missing secondary evidence',async()=>{
  const f=fixture({initial:{...run(50,'cancelled'),telemetrySequence:81}});
  f.state.pageFailure=()=>new Response('',{status:404});
  const a=f.attach();
  await flush();
  assert.equal(a.messages[0].run.status,'cancelled');
  assert.equal(a.messages[0].incomplete,true);
  assert.deepEqual(f.checks(),[0]);
  assert.equal(f.timers.size,0);
  assert.ok(f.streams[0].signal.aborted);
});

test('recover both sequences beyond the 80 record window before reconnecting, with unfiltered pages',async()=>{
  const initial={...run(),executionContext:{taskId:'t'}};
  const f=fixture({initial}),a=f.attach();
  await flush();
  const next={...initial,revision:21,telemetrySequence:475,logSequence:311};
  f.state.run=next;
  const delta={telemetryDelta:rows(396,80),logDelta:rows(232,80)};
  f.streams[0].emit(next,delta);
  f.streams[0].emit(next,delta);
  await flush();
  const messages=a.messages.filter(m=>m.run?.revision===21);
  assert.equal(messages.length,1);
  for(const [key,total] of [['telemetryDelta',475],['logDelta',311]]){
    assert.deepEqual(messages[0][key].map(e=>e.sequence),rows(1,total).map(e=>e.sequence));
  }
  const pages=f.calls.filter(c=>/\/(?:telemetry|logs)$/.test(c.path));
  assert.ok(pages.every(c=>!c.params.has('nodeId')&&(c.path.endsWith('/logs')||c.params.get('adapter')==='all')));
  assert.ok(pages.filter(c=>c.path.endsWith('/telemetry')).length>1);
  f.streams[0].end();
  await flush();
  await f.tick(5000);
  assert.equal(f.streams[1].params.get('after'),'475');
  assert.equal(f.streams[1].params.get('logsAfter'),'311');
  a.detach();
  assert.equal(f.timers.size,0);
});

test('Windows consumes the hidden log cursor, never exposes log bodies and never advances across a missing page',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  f.state.pageFailure=()=>Response.json({runId:'wrong',logs:rows(1,81)});
  f.state.run={...run(21),logSequence:81};
  f.streams[0].emit(f.state.run,{logDelta:rows(2,80)});
  await flush();
  assert.equal(f.streams.length,1);
  assert.equal(a.messages.filter(m=>m.run?.revision===21).length,0);
  f.state.pageFailure=null;
  await f.tick(5000);
  assert.equal(f.streams[1].params.get('logsAfter'),'81');
  assert.deepEqual(a.messages.at(-1).logDelta,[]);
  assert.deepEqual(f.calls.filter(c=>c.path.endsWith('/logs')).map(c=>c.params.get('after')),['0','0']);
  a.detach();
});

for(const [host,build,min] of [['localhost',false,5000],['remote.example',false,30000],['localhost',true,60000],['remote.example',true,60000]]){
  test(`two observers share backoff at ${host}, build=${build}`,async()=>{
    const f=fixture({host,initial:{...run(),kind:build?'build':''}}),a=f.attach(),b=f.attach();
    await flush();
    f.state.streamFailure=()=>new Response('',{status:503});
    f.streams[0].end();
    await flush();
    await f.tick(min-1);
    assert.deepEqual(f.checks(),[0]);
    a.detach();
    await f.tick(1);
    const c=f.attach();
    let elapsed=min;
    for(let wait=min*2;wait<=600000;wait*=2){
      await f.tick(Math.min(wait,300000));
      elapsed+=Math.min(wait,300000);
      assert.equal(f.checks().at(-1),elapsed);
    }
    b.detach();c.detach();
    const previous=f.calls.length;
    await f.tick(600000);
    assert.equal(f.calls.length,previous);
    assert.equal(f.timers.size,0);
  });
}

test('Retry-After with seconds and HTTP date can exceed the five minute cap',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  const unavailable=value=>new Response('',{status:429,headers:{'Retry-After':value}});
  f.state.statusFailure=()=>unavailable('420');
  f.streams[0].end();
  await flush();
  await f.tick(424999);
  assert.deepEqual(f.checks(),[0,5000]);
  f.state.statusFailure=()=>unavailable(new Date(905000).toUTCString());
  await f.tick(480000);
  assert.deepEqual(f.checks(),[0,5000,425000]);
  f.state.statusFailure=null;
  f.state.run=run(21,'succeeded');
  await f.tick(1);
  assert.equal(f.checks().at(-1),905000);
  assert.equal(a.messages.at(-1).stop,'done');
  assert.equal(f.timers.size,0);
});

test('no frames trigger fallback, closing the final port aborts an in-flight read, timeout never posts a command',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  let signal;
  f.state.statusFailure=s=>{signal=s;return new Promise(()=>{})};
  await f.tick(49999);
  assert.deepEqual(f.checks(),[0]);
  await f.tick(1);
  assert.equal(f.checks().length,2);
  a.detach();
  assert.equal(signal.aborted,true);
  assert.equal(f.timers.size,0);
  const b=f.attach();
  await flush();
  await f.tick(6*60*60*1000);
  assert.equal(b.messages.at(-1).stop,'timeout');
  assert.equal(f.timers.size,0);
  assert.ok(f.calls.every(c=>c.method==='GET'||c.method==='HEAD'&&c.path.endsWith('/wait')));
});

for(const status of ['running','failed']){
  test('pending Windows attempt advances only after reading the '+status+' attempt',async()=>{
    const initial=run();
    initial.nodes.dev={nodeId:'dev',attempt:1,status:'pending'};
    const f=fixture({initial}),a=f.attach();
    await flush();
    const stream=f.streams[0],hint=run(21,status);
    stream.emit({...hint,nodes:{dev:{nodeId:'dev',attempt:3,status}}});
    await flush();
    assert.deepEqual(f.checks(),[0]);
    f.state.run=run(22,status);
    stream.emit(hint);
    await flush();
    assert.deepEqual(f.checks(),[0,0]);
    const read=a.messages.find(m=>m.run?.revision===22);
    assert.equal(read.authority,true);
    assert.equal(read.run.nodes.dev.attempt,2);
    assert.equal(stream.signal.aborted,status==='failed');
    a.detach();
    assert.equal(f.timers.size,0);
  });
}

test('unknown connection starts at 60s and closing the last tab preserves a 429 deadline',async()=>{
  const f=fixture();
  f.state.streamFailure=()=>new Response('',{status:503});
  const a=f.attach();
  await flush();
  assert.equal(a.messages.at(-1).retryAt,60000);
  f.state.streamFailure=()=>new Response('',{status:429,headers:{'Retry-After':'300'}});
  await f.tick(60000);
  const pause=a.messages.at(-1);
  assert.equal(pause.retryAt,360000);
  a.detach();
  assert.equal(f.timers.size,0);
  await f.tick(100000);
  const b=f.attach({pause});
  await flush();
  await f.tick(199999);
  assert.equal(f.calls.filter(c=>c.method==='GET').length,2);
  f.state.streamFailure=null;
  f.state.run=run(25,'failed');
  await f.tick(1);
  assert.deepEqual(f.checks(),[360000]);
  assert.equal(b.messages.at(-1).stop,'done');
  assert.equal(f.timers.size,0);
});

test('a stricter late observer extends an already scheduled fallback',async()=>{
  const f=fixture(),a=f.attach({minimum:5000});
  await flush();
  f.streams[0].end();
  await flush();
  await f.tick(2000);
  const minimum=f.context.runWaitFloor({workflowSnapshot:{tags:['long-build']}});
  assert.equal(minimum,60000);
  const b=f.attach({minimum});
  a.detach();
  await f.tick(57999);
  assert.deepEqual(f.checks(),[0]);
  await f.tick(1);
  assert.deepEqual(f.checks(),[0,60000]);
  b.detach();
});

test('server follower receives the shared signal and never polls independently',async()=>{
  const f=fixture();
  f.state.role='follower';
  const a=f.attach(),b=f.attach();
  await flush();
  f.streams[0].end();
  await flush();
  await f.tick(600000);
  assert.deepEqual(f.checks(),[0]);
  for(const tab of [a,b])assert.equal(tab.messages.at(-1).stop,'manual');
  assert.equal(f.timers.size,0);
});

test('a stale receipt for the prior attempt cannot end a reset run during backoff',async()=>{
  const initial=run();
  initial.nodes.dev={nodeId:'dev',attempt:1,status:'pending'};
  const f=fixture({initial}),a=f.attach();
  await flush();
  f.state.run=run(22,'failed');
  f.state.run.nodes.dev.attempt=1;
  f.streams[0].emit(run(22,'succeeded'));
  await flush();
  await f.tick(5000);
  assert.equal(a.messages.at(-1).retryAt,15000);
  assert.equal(a.messages.filter(m=>m.run?.status==='failed').length,0);
  f.state.run=run(23,'succeeded');
  await f.tick(10000);
  assert.equal(a.messages.at(-2).run.nodes.dev.attempt,2);
  assert.equal(a.messages.at(-1).stop,'done');
});

test('unavailable SSE still permits an authoritative read after the initial delay',async()=>{
  const f=fixture();
  f.state.streamFailure=()=>new Response('',{status:503});
  const tab=f.attach();
  await flush();
  f.state.run=run(22,'succeeded');
  await f.tick(59999);
  assert.deepEqual(f.checks(),[]);
  await f.tick(1);
  assert.deepEqual(f.checks(),[60000]);
  assert.equal(tab.messages.at(-1).stop,'done');
  assert.equal(f.timers.size,0);
});

for(const limited of [false,true]){
  test('staggered browsers respect the next shared deadline, limited='+limited,async()=>{
    const a=fixture(),b=fixture();
    let until=0,held=false;
    a.state.elect=b.state.elect=(now,delay,claim,backoff)=>{
      if(claim){
        assert.ok(held);
        held=false;
        until=Math.max(until,now+backoff);
        return 'recorded';
      }
      if(held||now<until)return 'follower';
      held=true;
      until=now+delay;
      return 'leader';
    };
    const first=a.attach();
    await flush();
    a.streams[0].end();
    await flush();
    await b.tick(1000);
    const second=b.attach();
    await flush();
    a.state.streamFailure=b.state.streamFailure=()=>new Response('',{status:503});
    if(limited)a.state.statusFailure=()=>new Response('',{status:429,headers:{'Retry-After':'420'}});
    await a.tick(8000);
    await b.tick(7000);
    b.streams[0].end();
    await flush();
    await a.tick(5000);
    await b.tick(5000);
    const expected=limited?425000:15000;
    assert.equal(held,false);
    assert.equal(until,expected);
    assert.deepEqual(a.checks(),[0,5000]);
    assert.deepEqual(b.checks(),[1000]);
    assert.equal(second.messages.at(-1).stop,'manual');
    a.state.statusFailure=null;
    await a.tick(expected-13001);
    assert.deepEqual(a.checks(),[0,5000]);
    await a.tick(1);
    assert.deepEqual(a.checks(),[0,5000,expected]);
    assert.equal(until,expected+20000);
    first.detach();
    assert.equal(a.timers.size+b.timers.size,0);
  });
}

test('losing the recovery receipt stops automatic reads',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  f.state.loseReceipt=true;
  f.streams[0].end();
  await flush();
  await f.tick(5000);
  assert.equal(a.messages.at(-1).stop,'manual');
  await f.tick(600000);
  assert.deepEqual(f.checks(),[0,5000]);
  assert.equal(f.timers.size,0);
});

for(const channel of ['subscription','opening','event']){
  test('a service limit on '+channel+' reaches other browsers before recovery',async()=>{
    const a=fixture(),b=fixture();
    let until=0;
    a.state.elect=b.state.elect=(now,duration,claim,backoff)=>{
      if(backoff){until=Math.max(until,now+backoff);return 'recorded'}
      return now<until?'follower':'leader';
    };
    const first=a.attach();
    await flush();
    a.streams[0].end();
    await flush();
    await b.tick(1000);
    const limited=()=>new Response('',{status:429,headers:{'Retry-After':'420'}});
    if(channel==='subscription')b.state.streamFailure=limited;
    if(channel==='opening')b.state.statusFailure=limited;
    const second=b.attach();
    await flush();
    if(channel==='event'){
      b.state.statusFailure=limited;
      b.streams[0].emit(run(21,'failed'));
      await flush();
    }
    assert.equal(second.messages.at(-1).retryAt,421000);
    await a.tick(5000);
    assert.deepEqual(a.checks(),[0]);
    assert.equal(first.messages.at(-1).stop,'manual');
    assert.equal(until,421000);
    b.state.statusFailure=b.state.streamFailure=null;
    b.state.run=run(22,'failed');
    await b.tick(419999);
    assert.ok(b.checks().every(t=>t===1000));
    await b.tick(1);
    assert.equal(b.checks().at(-1),421000);
    assert.equal(second.messages.at(-1).stop,'done');
    assert.equal(a.timers.size+b.timers.size,0);
  });
}

test('a lost reservation receipt does not erase a longer service deadline on reopen',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  f.state.loseReceipt=true;
  f.state.statusFailure=()=>new Response('',{status:429,headers:{'Retry-After':'420'}});
  f.streams[0].end();
  await flush();
  await f.tick(5000);
  const pause=a.messages.findLast(m=>m.retryAt);
  assert.equal(a.messages.at(-1).stop,'manual');
  assert.equal(pause.retryAt,425000);
  await f.tick(1000);
  const b=f.attach({pause});
  await flush();
  await f.tick(418999);
  assert.deepEqual(f.checks(),[0,5000]);
  b.detach();
});

test('a mismatched attempt returns its recovery slot before stopping',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  let recorded=0;
  f.state.elect=(now,duration,claim,backoff)=>{
    if(!claim)return 'leader';
    recorded=now+backoff;
    return 'recorded';
  };
  f.state.run=run(24,'succeeded');
  f.state.run.nodes.dev.attempt=4;
  f.streams[0].end();
  await flush();
  await f.tick(5000);
  assert.equal(a.messages.at(-1).stop,'manual');
  assert.equal(recorded,15000);
  assert.equal(f.timers.size,0);
});

test('a pending Windows retry cannot run or succeed on the previous attempt',async()=>{
  const initial=run();
  initial.nodes.dev.status='pending';
  const f=fixture({initial}),a=f.attach();
  await flush();
  for(const status of ['running','succeeded']){
    f.state.run=run(21,status);
    f.streams[0].emit(f.state.run);
    await flush();
  }
  assert.deepEqual(f.checks(),[0]);
  assert.equal(a.messages.length,1);
  f.state.run=run(22,'failed');
  f.streams[0].emit(f.state.run);
  await flush();
  assert.equal(a.messages.at(-2).run.status,'failed');
  assert.equal(a.messages.at(-1).stop,'done');
});

test('a successor doubles the inherited delay when its first recovery is unchanged',async()=>{
  const f=fixture(),a=f.attach();
  await flush();
  f.state.inherited=10000;
  f.state.streamFailure=()=>new Response('',{status:503});
  f.streams[0].end();
  await flush();
  await f.tick(24999);
  assert.deepEqual(f.checks(),[0,5000]);
  await f.tick(1);
  assert.deepEqual(f.checks(),[0,5000,25000]);
  a.detach();
});

for(const retry of [0,90]){
  test('a cold stream retry waits behind another browser service deadline, retry='+retry,async()=>{
    const a=fixture(),b=fixture();
    let until=0;
    a.state.elect=b.state.elect=(now,duration,claim,backoff)=>{
      if(backoff){until=Math.max(until,now+backoff);return 'recorded'}
      return now<until?'follower':'leader';
    };
    const limited=seconds=>new Response('',{status:429,headers:{'Retry-After':String(seconds)}});
    a.state.streamFailure=()=>retry?limited(retry):new Response('',{status:503});
    const first=a.attach();
    await flush();
    await b.tick(1000);
    b.state.streamFailure=()=>limited(420);
    const second=b.attach();
    await flush();
    assert.equal(until,421000);
    a.state.streamFailure=null;
    await a.tick(420999);
    assert.deepEqual(a.calls.filter(c=>c.method==='GET').map(c=>c.at),[0]);
    assert.equal(first.messages.at(-1).stop,'manual');
    second.detach();
    assert.equal(a.timers.size+b.timers.size,0);
  });
}

test('independent browsers losing successive leader streams do not both poll',async()=>{
  const a=fixture(),b=fixture();
  let until=0;
  a.state.elect=b.state.elect=(now,delay,claim,backoff)=>{
    if(claim){until=Math.max(until,now+backoff);return 'recorded'}
    if(now<until)return 'follower';
    until=now+delay;
    return 'leader';
  };
  const first=a.attach();
  await flush();
  a.streams[0].end();
  await flush();
  await b.tick(1000);
  const second=b.attach();
  await flush();
  b.streams[0].end();
  await flush();
  await a.tick(5000);
  await b.tick(5000);
  assert.deepEqual(a.checks(),[0,5000]);
  assert.deepEqual(b.checks(),[1000]);
  assert.equal(second.messages.at(-1).stop,'manual');
  first.detach();
});

for(const first of [true,false]){
  test('a progress update respects the previous slot before shortening the delay, cold='+first,async()=>{
    const f=fixture();
    let next=0;
    f.state.elect=(now,delay,claim,backoff)=>{
      if(claim){next=Math.max(next,now+backoff);return 'recorded'}
      if(now<next)return 'follower';
      next=now+delay;
      return 'leader';
    };
    const offline=()=>new Response('',{status:503});
    if(first)f.state.streamFailure=offline;
    const tab=f.attach();
    await flush();
    if(!first){
      f.state.streamFailure=offline;
      f.streams[0].end();
      await flush();
      await f.tick(5000);
    }
    f.state.run=run(22);
    await f.tick(first?60000:10000);
    assert.equal(tab.messages.at(-1).retryAt,next);
    f.state.run=run(23,'succeeded');
    await f.tick(first?60000:10000);
    assert.deepEqual(f.checks(),first?[60000,120000]:[0,5000,15000,25000]);
    assert.equal(tab.messages.at(-1).stop,'done');
    assert.equal(f.timers.size,0);
  });
}
