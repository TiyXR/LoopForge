import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

const identity = { accountAlias: 'a'.repeat(24), workspaceAlias: 'b'.repeat(24) };
const runner = { id: 'windows', os: 'windows', arch: 'amd64', name: 'Windows PC', ownerUserId: 1,
  status: 'online', canUseInProject: true, runnerVersion: '0.13.10', runLimit: 1,
  runtimes: [{ provider: 'codex', status: 'online', authMode: 'local', version: '0.179.0',
    capabilities: ['windows_codex_loop_v1'], windowsIdentity: identity }] };
const selection = { projectId: 'one', workflowId: 'flow-1', workflowRevision: 2, sandboxProfileId: 'native',
  runnerId: runner.id, runnerVersion: runner.runnerVersion, ownerUserId: 1, nodeId: 'reader',
  agentId: 'read', agentVersion: 3, agentPromptHash: 'c'.repeat(64), materialPath: '材料 A/库存.txt',
  gateResultPath: '.agentflow/gate-results/reader/attempt-1.json', cliVersion: '0.179.0',
  authMode: 'local', identity, model: 'live', effort: 'high' };

async function setup(t) {
  const app = await loadApp();
  t.after(app.close);
  app.router.get('/api/runners?projectId=one', [runner, {id:'linux',name:'Linux',os:'linux',canUseInProject:true,status:'online'}]);
  app.router.get(/^\/api\/executor-models/, ({ url }) => url.searchParams.get('runnerId') === 'windows'
    ? { codex: { configured: true, source: 'windows_login', models: [
      { id: 'live', efforts: [{ value: 'high', label: 'High' }] },
      { id: 'other', efforts: [{ value: 'medium', label: 'Medium' }] }] } }
    : { codex: { configured: true, models: [{ id: 'historical' }] } });
  app.evaluate(`
    state.currentUser={id:1};state.projectFilter='one';state.runnerProjectId='one';
    state.data.projects=[{id:'one',name:'One',ownerId:1}];
    state.data.executors=[{id:'codex',name:'Codex',kind:'codex'}];
    state.data.agents=[{id:'read',name:'Read',projectId:'one',prompt:'材料 A/库存.txt submit_gate_result',executorId:'codex',model:'historical',effort:'high'}];
    state.data.workflows=[{id:'flow-1',projectId:'one',name:'Review',revision:2,enabled:true,status:'published',sandboxProfileId:'native',
      nodes:[{id:'reader',name:'Reader',type:'agent',agentId:'read',maxAttempts:3,maxReworks:4,onFailure:'reject'}],edges:[]}];
    state.workflow=state.data.workflows[0];state.selectedNode='reader';
  `);
  const get = selector => app.document.querySelector(selector);
  const set = (selector, value, event = 'input') => {
    const el = get(selector);
    el.value = value;
    el.dispatchEvent(new app.window.Event(event, { bubbles: true }));
  };
  return { app, get, set };
}

test('only the online owner can request a fresh Windows catalog, once per click', async t => {
  const { app, get } = await setup(t);
  const probe = '/api/runners/windows/models/probe';
  const deferred = Promise.withResolvers();
  app.router.post(probe, () => deferred.promise);
  app.router.get('/api/runners/default?projectId=one', {});
  app.router.post('/api/runners/bind-codes', { code: 'SYNTHETIC', expiresAt: '2099-01-01T00:00:00Z' });
  app.evaluate(`state.runners=[${JSON.stringify(runner)}];renderRunnersView()`);
  const button = '[data-windows-codex-probe]';
  assert.ok(get(button));
  assert.match(get('#runnersList').textContent, /aaaaaaaaaaaaaaaaaaaaaaaa/);
  assert.equal(app.router.calls.filter(c => c.path === probe).length, 0);
  get(button).click();
  assert.equal(get(button).disabled, true);
  get(button).click();
  deferred.resolve({ status: 200, body: {} });
  await settle(5);
  assert.deepEqual(app.router.calls.filter(c => c.path === probe).map(c => c.body), [{ provider: 'codex' }]);
  app.evaluate('state.currentUser={id:2};renderRunnersView()');
  assert.equal(get(button), null);
  assert.doesNotMatch(get('#runnersList').textContent, /aaaaaaaaaaaaaaaaaaaaaaaa/);
});

test('changing to Windows clears inherited settings and offers only exact model-effort pairs', async t => {
  const { app, get, set } = await setup(t);
  app.evaluate('openAgentWizard(state.data.agents[0],1,{loaded:true})');
  await settle(4);
  set('#agentForm [name="executionRunnerId"]', 'windows', 'change');
  await settle(4);
  set('#agentForm [name="executorId"]', 'codex', 'change');
  assert.equal(get('#agentModelPicker [name="modelChoice"]').value, '');
  assert.equal(get('#agentEffortPicker [name="effort"]').value, '');
  assert.equal(get('#agentModelPicker [data-id="historical"]'), null);
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  assert.equal(app.router.calls.filter(c => c.method === 'PUT' && c.path === '/api/agents').length, 0);
  get('#agentModelPicker [data-id="live"]').click();
  assert.equal(get('#agentEffortPicker [data-id=""]'), null);
  assert.equal(get('#agentEffortPicker [data-id="medium"]'), null);
  get('#agentEffortPicker [data-id="high"]').click();
  assert.equal(get('#agentEffortPicker [name="effort"]').value, 'high');
  get('#agentModelPicker [data-id="other"]').click();
  assert.equal(get('#agentEffortPicker [name="effort"]').value, '');
  assert.equal(get('#agentEffortPicker [data-id="high"]'), null);
  get('#agentEffortPicker [data-id="medium"]').click();
  get('#agentForm [name="shared"]').checked=true;
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  assert.equal(app.router.calls.filter(c => c.method === 'PUT' && c.path === '/api/agents').length, 0);
  get('#agentForm [name="shared"]').checked=false;
  app.router.put('/api/agents', call => ({ status: 200, body: call.body }));
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  const saved = app.router.calls.find(c => c.method === 'PUT' && c.path === '/api/agents').body;
  assert.equal(saved.executionRunnerId, 'windows');
  assert.equal(saved.model, 'other');
  assert.equal(saved.effort, 'medium');
});

test('explicit Windows step selection pins one attempt, zero rework and stop on failure', async t => {
  const { app, get, set } = await setup(t);
  app.evaluate("state.data.agents[0].executionRunnerId='windows';state.workflow.nodes[0].rejectTo='old';renderProperties()");
  await settle(4);
  set('#flowExecutionRunner', 'windows');
  await settle(4);
  const n = app.evaluate('state.workflow.nodes[0]');
  assert.equal(n.maxAttempts, 1);
  assert.equal(n.maxReworks, 0);
  assert.equal(n.onFailure, 'fail');
  assert.equal(n.rejectTo, '');
  assert.equal(get('[data-p="maxReworks"]').value, '0');
  assert.equal(get('[data-p="maxAttempts"]').disabled, true);
  assert.equal(get('[data-fail="reject"]').disabled, true);
  set('#flowExecutionRunner','linux');
  await settle(4);
  assert.equal(n.maxAttempts,3);
  assert.equal(n.maxReworks,4);
  assert.equal(n.onFailure,'reject');
  assert.equal(n.rejectTo,'old');
  assert.equal(get('[data-p="maxReworks"]').disabled,false);
});

test('a saved Windows step unlocks the editor when the binding is cleared', async t => {
  const {app,get,set}=await setup(t);
  app.evaluate(`state.data.agents[0].executionRunnerId='windows';
    Object.assign(state.workflow.nodes[0],{executionRunnerId:'windows',maxAttempts:1,maxReworks:0,onFailure:'fail'});
    renderProperties()`);
  await settle(3);
  assert.equal(get('[data-p="maxAttempts"]').disabled,true);
  set('#flowExecutionRunner','');
  await settle(3);
  assert.equal(get('[data-p="maxAttempts"]').disabled,false);
  assert.equal(get('[data-fail="reject"]').disabled,false);
});

test('script, child LOOP and multi-step graphs exclude Windows', async t => {
  const { app, get }=await setup(t);
  app.evaluate("state.data.agents[0].executionRunnerId='windows'");
  for(const type of ['script','sop','agent']){
    app.evaluate(`state.workflow.nodes[0].type='${type}';if('${type}'==='agent')state.workflow.nodes.push({id:'extra',type:'agent',agentId:'read'});renderProperties()`);
    await settle(3);
    assert.equal(get('#flowExecutionRunner option[value="windows"]'),null);
    assert.ok(get('#flowExecutionRunner option[value="linux"]'));
  }
});

test('hash changes invalidate consent and the reviewed launch sends one frozen choice without free input', async t => {
  const { app, get, set } = await setup(t);
  const digest = 'f'.repeat(64);
  app.router.post('/api/runs/preflight', ({ body }) => ({
    workflowId: selection.workflowId, target: 'runner', machine: runner.name,
    windowsCodex: { ...selection, materialSHA256: body.materialSHA256 },
    blocker: body.materialSHA256 ? '' : 'missing hash' }));
  app.router.post('/api/runs', { status: 409, body: { error: 'catalog changed' } });
  app.evaluate("openRunModal('flow-1',{projectId:'one',repositoryId:''})");
  await settle(4);
  const start = get('#confirmRun');
  assert.equal(start.disabled, true);
  assert.equal(get('#runModalTaskFields').hidden, true);
  assert.ok(get('#windowsConfirmSelection').disabled);
  for (const hash of ['a'.repeat(64), digest]) {
    set('#windowsMaterialSHA256', hash);
    assert.equal(get('#windowsConfirmSelection').checked, false);
    assert.equal(start.disabled, true);
    get('#windowsCheckMaterial').click();
    await settle(4);
    assert.equal(start.disabled, true);
    assert.match(get('#windowsCodexReview').textContent, /live · high/);
    get('#windowsConfirmSelection').click();
    assert.equal(start.disabled, false);
  }
  get('#runInput').value='stale input';
  app.evaluate("state.runModalKnowledgeRefs=['stale']");
  start.click();
  start.click();
  await settle(5);
  const runs = app.router.calls.filter(c => c.path === '/api/runs' && c.method === 'POST');
  assert.equal(runs.length, 1);
  assert.deepEqual(runs[0].body, { projectId: 'one', workflowId: 'flow-1', repositoryId: '', windowsCodex: { ...selection, materialSHA256: digest } });
  assert.equal(start.disabled, true);
  assert.equal(get('#windowsConfirmSelection').disabled, true);
});

test('Windows run detail shows evidence and the blocker without recovery actions', async t => {
  const {app,get}=await setup(t);
  app.evaluate(`
    state.activeRun={id:'fixture',workflowId:'flow-1',status:'failed',
      workflowSnapshot:state.workflow,executionContext:{projectId:'one',windowsCodex:${JSON.stringify(selection)}},
      nodes:{reader:{status:'failed',attempt:1,error:'synthetic blocker'}}};
    state.selectedRun='fixture';state.selectedRunNode='reader';renderRunDetail(state.activeRun);
  `);
  const detail=get('#runDetail');
  assert.match(detail.textContent,/synthetic blocker/);
  assert.match(detail.querySelector('.windows-codex-detail').textContent,/live · high/);
  assert.equal(detail.querySelector('.node-rerun-row,[data-retry-node],[data-pause-run],[data-resume-run],[data-pass-node],[data-run-pane="eval"]'),null);
  const evidence=app.evaluate(`telemetryItemHTML({name:'usage.final',category:'usage',model:'observed',attributes:{source:'account/usage/read',effort:'confirmed'}})`);
  assert.match(evidence,/observed · confirmed/);
  assert.match(evidence,/服务端已核实|Verified by the service/);
  const local=app.evaluate(`telemetryItemHTML({name:'usage.final',category:'usage',model:'checked',attributes:{source:'codex/turn_context',effort:'high'}})`);
  assert.match(local,/CLI 已核对，服务端未核实|CLI verified, not verified by the service/);
  assert.match(local,/checked · high/);
  const missing=app.evaluate(`telemetryItemHTML({name:'usage.final',category:'usage',model:'requested',attributes:{effort:'high'}})`);
  assert.doesNotMatch(missing,/服务端已核实|CLI 已核对|Verified by the service|CLI verified/);
  assert.doesNotMatch(evidence,/live · high/);
  const read=app.evaluate(`telemetryItemHTML({name:'codex.material.read',category:'tool',attributes:{pathMatched:true,exitCode:0,sha256:'fixture-digest'}})`);
  assert.match(read,/SHA-256 · fixture-digest/);
});
