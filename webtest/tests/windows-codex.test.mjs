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

async function setup(t, machine = runner) {
  const app = await loadApp();
  t.after(app.close);
  app.router.get('/api/runners?projectId=one', [machine, {id:'linux',name:'Linux',os:'linux',canUseInProject:true,status:'online'}]);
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
  const path = '外部资料/批次 清单.csv';
  const material = get('[name="windowsMaterialPath"]');
  assert.match(get('#agentExecutionRunnerHint').textContent,/相对路径|relative material path/);
  assert.equal(material.disabled, false);
  assert.equal(material.value, '');
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  assert.equal(app.router.calls.filter(c => c.method === 'PUT' && c.path === '/api/agents').length, 0);
  material.value = path;
  app.evaluate(`state.agentDraft.prompt=${JSON.stringify(path+' submit_gate_result')}`);
  app.router.put('/api/agents', call => ({ status: 200, body: call.body }));
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  const saved = app.router.calls.find(c => c.method === 'PUT' && c.path === '/api/agents').body;
  assert.equal(saved.executionRunnerId, 'windows');
  assert.equal(saved.model, 'other');
  assert.equal(saved.effort, 'medium');
  assert.equal(saved.windowsMaterialPath, path);
  assert.equal(saved.windowsOutputSchema, undefined);
  app.evaluate('openAgentWizard(state.data.agents[0],1,{loaded:true})');
  await settle(4);
  assert.equal(get('[name="windowsMaterialPath"]').value, path);
});

test('explicit Windows step selection pins one attempt, zero rework and stop on failure', async t => {
  const { app, get, set } = await setup(t);
  app.evaluate("state.data.agents[0].executionRunnerId='windows';state.workflow.nodes[0].rejectTo='old';state.workflow.nodes[0].carryOver=['failed_checks'];renderProperties()");
  await settle(4);
  set('#flowExecutionRunner', 'windows');
  await settle(4);
  const n = app.evaluate('state.workflow.nodes[0]');
  assert.equal(n.maxAttempts, 1);
  assert.equal(n.maxReworks, 0);
  assert.equal(n.onFailure, 'fail');
  assert.equal(n.rejectTo, '');
  assert.equal(n.carryOver.length,0);
  assert.equal(get('[data-p="maxReworks"]').value, '0');
  assert.equal(get('[data-p="maxAttempts"]').disabled, true);
  assert.equal(get('[data-fail="reject"]').disabled, true);
  set('#flowExecutionRunner','linux');
  await settle(4);
  assert.equal(n.maxAttempts,3);
  assert.equal(n.maxReworks,4);
  assert.equal(n.onFailure,'reject');
  assert.equal(n.rejectTo,'old');
  assert.deepEqual(Array.from(n.carryOver),['failed_checks']);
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

test('script, child LOOP and multi-step graphs exclude the v1 Windows runner', async t => {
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
  assert.equal(detail.querySelector('.node-rerun-row,[data-windows-retry],[data-retry-node],[data-pause-run],[data-resume-run],[data-pass-node],[data-run-pane="eval"]'),null);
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

const rolesMachine = { ...runner, runnerVersion: '0.13.12',
  runtimes: [{ ...runner.runtimes[0], capabilities: ['windows_codex_loop_v2'] }] };
const parallelMachine = { ...runner, runnerVersion: '0.13.13', runLimit: 5,
  runtimes: [{ ...runner.runtimes[0], capabilities: ['windows_codex_loop_v3'] }] };

test('only a v3 owner can edit Windows concurrency, including before probing or while offline', async t => {
  const { app, get } = await setup(t, parallelMachine);
  const machines = [
    { ...runner, id: 'v1' }, { ...rolesMachine, id: 'v2' }, { ...parallelMachine, id: 'shared', ownerUserId: 2 },
    { ...parallelMachine, id: 'offline', status: 'offline', runtimes: [] },
    { ...parallelMachine, id: 'fresh', runtimes: [{ provider: 'codex', status: 'offline', authMode: 'local' }] },
  ];
  app.evaluate(`state.runners=${JSON.stringify(machines)};renderRunnersView()`);
  assert.deepEqual([...app.document.querySelectorAll('[data-runner-run-limit]')].map(el => el.dataset.runnerRunLimit), ['offline', 'fresh']);
  const labels = [...app.document.querySelectorAll('.runner-limit-label')].map(el => el.textContent);
  assert.equal(labels.filter(label => /最多同时运行 1 条.*升级至 Runner 0\.13\.13/.test(label)).length, 2);
  assert.ok(labels.includes('最多同时运行 5 条'));
  assert.equal(get('[data-runner-run-limit="offline"]').value, '5');
  assert.match(get('#runnersList').textContent, /尚不可执行/);
  for (const id of ['v1','v2','shared']) await app.evaluate(`saveRunnerRunLimit('${id}','9')`);
  assert.equal(app.router.calls.filter(c => c.path.endsWith('/run-limit')).length, 0);
});

test('v3 edits survive a late refresh and one pending save, then restore server values on failure', async t => {
  const machine = { ...parallelMachine, load: { runningRuns: 2, occupiedRuns: 2, queuedRuns: 1 } };
  const { app, get, set } = await setup(t, machine);
  const endpoint = '/api/runners/windows/run-limit', list = '/api/runners?projectId=one';
  const input = '[data-runner-run-limit="windows"]';
  const saves = () => app.router.calls.filter(c => c.path === endpoint && c.method === 'PUT').map(c => c.body.runLimit);
  app.router.get('/api/runners/default?projectId=one', {});
  app.evaluate(`state.runnerBindCode={code:'fixture',expiresAt:'2099-01-01T00:00:00Z'}`);
  await app.evaluate('refreshRunners()');
  assert.equal(get(input).value, '5');
  assert.equal(get('#runnersList .runner-load').textContent, '运行中 2 / 5 · 排队 1');
  const refresh = Promise.withResolvers(), save = Promise.withResolvers();
  app.router.get(list, () => refresh.promise);
  const loading = app.evaluate('refreshRunners(true)');
  get(input).focus();
  set(input, '1');
  refresh.resolve([machine]);
  await loading;
  assert.equal(get(input).value, '1');
  assert.equal(app.document.activeElement, get(input));
  app.router.get(list, () => [machine]);
  app.router.put(endpoint, () => save.promise);
  set(input, '1', 'change');
  app.evaluate('renderRunnersView()');
  assert.equal(get(input).disabled, true);
  assert.equal(get(input).value, '1');
  set(input, '8', 'change');
  assert.deepEqual(saves(), [1]);
  machine.runLimit = 1;
  save.resolve(machine);
  await settle(5);
  assert.equal(get(input).disabled, false);
  assert.equal(get(input).value, '1');
  assert.equal(get('#runnersList .runner-load').textContent, '运行中 2 / 1 · 排队 1');
  set(input, '0.5', 'change');
  assert.deepEqual(saves(), [1]);
  assert.equal(get(input).value, '1');
  app.router.put(endpoint, ({ body }) => {
    machine.runLimit = body.runLimit;
    return machine;
  });
  for (const value of ['0', '4', '']) {
    set(input, value, 'change');
    await settle(5);
    assert.equal(get(input).value, value === '4' ? '4' : '');
  }
  assert.deepEqual(saves(), [1,0,4,0]);
  app.router.put(endpoint, { status: 409, body: { error: 'binding changed' } });
  machine.runLimit = 3;
  set(input, '9', 'change');
  await settle(5);
  assert.equal(get(input).value, '3');
  assert.equal(get(input).disabled, false);
  assert.match(get('#toastContainer').textContent, /并发上限保存失败.*binding changed/);
  assert.deepEqual(saves(), [1,0,4,0,9]);
});

const roles = ['requirements', 'design', 'development', 'review', 'test'].map((key, i) => ({
  key, nodeId: `step-${i}`, agentId: `private-${key}`, agentVersion: i + 4,
}));
const published = { ...selection, runnerVersion: rolesMachine.runnerVersion, nodeId: roles[0].nodeId,
  agentId: roles[0].agentId, agentVersion: roles[0].agentVersion, roles, roleSetSHA256: 'd'.repeat(64),
  repositoryId: 'brief-repository', taskBranch: 'feature/example', service: 'example-svc',
  baselineSha: 'e'.repeat(40), model: 'gpt-6.3-astra', effort: 'high' };
delete published.materialPath;

async function setupRoles(t, machine = rolesMachine) {
  const fixture = await setup(t, machine);
  fixture.app.evaluate(`
    state.data.projects[0].defaultRepositoryId='other';
    state.data.repositories=[{id:'other',projectId:'one',name:'Project default'}];
    const roleFixtures=${JSON.stringify(roles)};
    state.data.agents=roleFixtures.map(r=>({id:r.agentId,name:r.key,projectId:'one',executionRunnerId:'windows',
      executorId:'codex',model:'live',effort:'high',prompt:'Role instructions',version:88}));
    state.workflow.nodes=roleFixtures.map(r=>({id:r.nodeId,name:r.key,type:'agent',agentId:r.agentId,
      executionRunnerId:'windows',onFailure:'fail',maxAttempts:1,maxReworks:0}));
    state.workflow.nodes[0].nodePrompt='{"goal":"Example"}';
    state.workflow.edges=[{id:'req-design',source:'step-0',target:'step-1'}];
    state.selectedNode='step-0';
  `);
  return fixture;
}

test('opening and saving an imported Windows step does not add retry context',async t=>{
  const {app}=await setupRoles(t);
  app.router.put('/api/workflows',call=>({status:200,body:call.body}));
  app.evaluate('renderProperties()');
  await settle(4);
  await app.evaluate('saveWorkflow()');
  const saved=app.router.calls.find(c=>c.method==='PUT'&&c.path==='/api/workflows').body;
  for(const n of saved.nodes)assert.equal(n.carryOver?.length||0,0);
});

test('saving before the machine settings load cannot silently remove the selected material',async t=>{
  const {app}=await setup(t);
  app.evaluate(`
    Object.assign(state.data.agents[0],{executionRunnerId:'windows',windowsMaterialPath:'fixtures/a.txt',prompt:'fixtures/a.txt submit_gate_result'});
    openAgentWizard(state.data.agents[0],1,{loaded:true});
    void persistAgent(document.querySelector("#agentForm"))`);
  await settle(4);
  assert.equal(app.router.calls.some(c=>c.method==='PUT'&&c.path==='/api/agents'),false);
});

test('a Windows role keeps its imported schema verbatim and supports a multi-step brief', async t => {
  const { app, get } = await setupRoles(t);
  const schema = '{\n  "type": "object", "properties": {}\n}';
  app.router.put('/api/agents', call => ({ status: 200, body: call.body }));
  app.evaluate(`state.data.agents[0].windowsOutputSchema=${JSON.stringify(schema)};
    openAgentWizard(state.data.agents[0],1,{loaded:true})`);
  await settle(4);
  assert.ok(get('[name="windowsMaterialPath"]').disabled);
  assert.match(get('#agentExecutionRunnerHint').textContent,/共同规则|common rule/);
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  const saved = app.router.calls.find(c => c.method === 'PUT' && c.path === '/api/agents').body;
  assert.equal(saved.windowsOutputSchema, schema);
  assert.equal(saved.windowsMaterialPath, undefined);
  app.evaluate('state.workflow.nodes[0].executionRunnerId="";renderProperties()');
  await settle(4);
  assert.ok(get('#flowExecutionRunner option[value="windows"]'));
});

for (const machine of [rolesMachine, parallelMachine]) test(`Windows ${machine.runnerVersion} roles omit the default repository and submit one reviewed choice without free input`, async t => {
  const { app, get } = await setupRoles(t, machine);
  assert.equal(app.evaluate(`flowAllowsWindows(state.workflow.nodes[0],${JSON.stringify(machine)})`), true);
  const choice = { ...published, runnerVersion: machine.runnerVersion };
  app.router.post('/api/runs/preflight', { workflowId: 'flow-1', target: 'runner', windowsCodex: choice, repositories: [] });
  app.router.post('/api/runs', { status: 409, body: { error: 'binding changed' } });
  app.evaluate("openRunModal('flow-1',{projectId:'one'})");
  await settle(5);
  const request = app.router.calls.find(c => c.path === '/api/runs/preflight');
  assert.deepEqual(request.body, { projectId: 'one', workflowId: 'flow-1' });
  assert.equal(get('#runModalRepositoryFields').hidden, true);
  assert.equal(get('#runModalTaskFields').hidden, true);
  assert.equal(get('#windowsMaterialSHA256'), null);
  assert.doesNotMatch(get('#runWorkflowReadiness').textContent, /无绑定仓库|No repository bound/);
  const review = get('#windowsCodexReview').textContent;
  for (const field of ['repositoryId','service','taskBranch','baselineSha','roleSetSHA256']) assert.ok(review.includes(published[field]));
  for (const role of roles) assert.ok(review.includes(`${role.agentId} v${role.agentVersion}`));
  const start = get('#confirmRun');
  assert.equal(start.disabled, true);
  get('#windowsConfirmSelection').click();
  assert.equal(start.disabled, false);
  get('#runInput').value='stale input';
  app.evaluate("state.runModalKnowledgeRefs=['stale']");
  start.click();
  start.click();
  await settle(5);
  const posts = app.router.calls.filter(c => c.path === '/api/runs' && c.method === 'POST');
  assert.equal(posts.length, 1);
  assert.deepEqual(posts[0].body, { projectId: 'one', workflowId: 'flow-1', windowsCodex: choice });
  assert.equal(start.disabled, true);
  assert.equal(get('#windowsConfirmSelection').disabled, true);
});

test('switching away from a Windows preflight ignores late results and preserves the normal project repository', async t => {
  const { app, get, set } = await setupRoles(t);
  const pending = Promise.withResolvers();
  app.router.post('/api/runs/preflight', ({ body }) => body.workflowId === 'flow-1'
    ? pending.promise : { workflowId: 'normal', target: 'cloud', repositories: ['other'] });
  app.evaluate(`state.data.workflows.push({id:'normal',projectId:'one',name:'Normal',revision:1,enabled:true,status:'published',nodes:[],edges:[]});
    openRunModal('flow-1',{projectId:'one'})`);
  await settle(5);
  set('#runWorkflowChoice','normal','change');
  await settle(4);
  pending.resolve({ status: 200, body: { workflowId: 'flow-1', windowsCodex: published } });
  await settle(4);
  assert.equal(get('#windowsConfirmSelection'), null);
  assert.equal(get('#runModalRepositoryFields').hidden, false);
  assert.equal(get('#runRepositoryChoice').value, 'other');
  assert.equal(get('#runModalTaskFields').hidden, false);
  assert.equal(get('#confirmRun').disabled, false);
});

test('Windows role results show frozen versions, attempt and failed Gate without a manual pass', async t => {
  const { app, get } = await setupRoles(t);
  const {nodes}=renderRoleFailure(app,1);
  nodes['step-1'].gateResult={decision:'fail',reason:'design rejected'};
  renderRoleFailure(app,1,{nodes});
  const detail = get('.windows-codex-detail');
  assert.match(detail.textContent,/private-design v5/);
  assert.doesNotMatch(detail.textContent,/private-design v88/);
  assert.match(detail.querySelector('[data-windows-role-result="step-1"]').textContent,/2.*Gate fail/);
  assert.match(get('#runDetail').textContent,/design rejected/);
  assert.equal(get('#runDetail [data-pass-node]'),null);
  app.evaluate('state.currentUser={id:2};renderRunDetail(state.activeRun)');
  assert.equal(get('.windows-codex-detail'),null);
});

function renderRoleFailure(app, failed, extra={}) {
  const nodes=Object.fromEntries(roles.map(({nodeId},i)=>[nodeId,{
    nodeId,status:i===failed?'failed':i<failed?'succeeded':'pending',attempt:i<=failed?i+1:0,
    reworkCount:i===2?1:0,error:i===failed?'synthetic blocker':'',
  }]));
  const run={id:'role-run',workflowId:'flow-1',status:'failed',revision:12,
    executionContext:{projectId:'one',windowsCodex:published},nodes,...extra};
  app.evaluate(`state.activeRun={...${JSON.stringify(run)},workflowSnapshot:state.workflow};
    state.selectedRun='role-run';state.selectedRunNode='step-${failed}';renderRunDetail(state.activeRun)`);
  return run;
}

test('only the owner sees retries for the failed role and the eligible upstream step', async t => {
  const { app, get } = await setupRoles(t);
  const buttons=()=>[...app.document.querySelectorAll('[data-windows-retry]')].map(b=>b.dataset.windowsRetry);
  for(const [failed,want] of [[0,[0]],[1,[1]],[2,[2,1]],[3,[3,2]],[4,[4,2]]]){
    renderRoleFailure(app,failed);
    assert.deepEqual(buttons(),want.map(i=>`step-${i}`));
    assert.equal(get('#runDetail [data-pass-node],#runDetail [data-retry-node]'),null);
  }
  const { nodes }=renderRoleFailure(app,3);
  nodes['step-2'].status='skipped';
  renderRoleFailure(app,3,{nodes});
  assert.deepEqual(buttons(),['step-3']);
  nodes['step-3'].gateResult={decision:'rework'};
  renderRoleFailure(app,3,{nodes});
  assert.deepEqual(buttons(),['step-1']);
  nodes['step-2'].status='succeeded';
  renderRoleFailure(app,3,{nodes});
  assert.deepEqual(buttons(),['step-2']);
  const dev=renderRoleFailure(app,2);
  dev.nodes['step-2'].gateResult={decision:'rework'};
  renderRoleFailure(app,2,{nodes:dev.nodes});
  assert.deepEqual(buttons(),['step-1']);
  renderRoleFailure(app,3,{workspaceCleanedAt:'2026-12-20T12:00:00Z'});
  assert.deepEqual(buttons(),[]);
  app.evaluate('state.currentUser={id:2}');
  renderRoleFailure(app,3);
  assert.deepEqual(buttons(),[]);
});

test('owner confirms an exact target and attempt, never resubmits or overwrites another run', async t => {
  const { app, get } = await setupRoles(t);
  const path='/api/runs/role-run/retry', pending=Promise.withResolvers();
  app.router.post(path,()=>pending.promise);
  renderRoleFailure(app,4);
  const target=()=>get('[data-windows-retry="step-2"]');
  const submit=reason=>{
    get('#confirmPromptMultiline').value=reason;
    get('#confirmOkBtn').click();
  };
  const posts=()=>app.router.calls.filter(c=>c.method==='POST'&&c.path===path);
  for(const reason of ['  ','a\0b','错'.repeat(1334)]){
    target().click();
    submit(reason);
    await settle(2);
    assert.equal(posts().length,0);
  }
  target().click();
  app.evaluate('state.activeRun.revision++');
  submit('stale result');
  await settle(2);
  assert.equal(posts().length,0);
  renderRoleFailure(app,4);
  target().click();
  assert.match(get('#confirmMessage').textContent,/step-4.*step-2.*3/);
  assert.ok(get('[data-windows-retry="step-4"]').disabled);
  const reason='错'.repeat(1333)+'x';
  submit(reason);
  target().click();
  await settle(2);
  assert.equal(posts().length,1);
  assert.deepEqual(posts()[0].body,{nodeId:'step-2',reason,windowsCodex:published,
    expected:{revision:12,status:'succeeded',attempt:3,reworkCount:1}});
  app.evaluate(`state.selectedRun='other';state.activeRun={id:'other'}`);
  pending.resolve({workspaceRestore:{status:'restoring'}});
  await settle(4);
  assert.equal(posts().length,1);
  assert.equal(app.router.calls.some(c=>c.path.endsWith('/workspace/restore')),false);
  assert.equal(app.evaluate('state.activeRun.id'),'other');
});

test('a new read-only Windows role can include the material path in the first saved instructions', async t => {
  const {app,get,set}=await setup(t);
  app.router.put('/api/agents', call => ({status:200,body:call.body}));
  app.evaluate('openAgentWizard();setAgentCreateStep(2)');
  await settle(4);
  set('#agentForm [name="name"]','Reader');
  set('#agentForm [name="executionRunnerId"]','windows','change');
  await settle(4);
  set('#agentForm [name="executorId"]','codex','change');
  get('#agentModelPicker [data-id="live"]').click();
  get('#agentEffortPicker [data-id="high"]').click();
  const path='报告/原始数据.tsv',instructions=`Read ${path} and call submit_gate_result.`;
  set('[name="windowsMaterialPath"]',path);
  app.evaluate('setAgentCreateStep(3)');
  assert.equal(get('[name="windowsMaterialPrompt"]').disabled,false);
  set('[name="windowsMaterialPrompt"]',instructions);
  await app.evaluate('persistAgent(document.querySelector("#agentForm"))');
  const saved=app.router.calls.find(c=>c.method==='PUT'&&c.path==='/api/agents').body;
  assert.equal(saved.windowsMaterialPath,path);
  assert.equal(saved.prompt,instructions);
});

test('the owner can retry the failed step once, and a rejected request refreshes the original run', async t => {
  const {app,get}=await setupRoles(t);
  const run=renderRoleFailure(app,2);
  const path='/api/runs/role-run';
  app.router.post(path+'/retry',{status:409,body:{error:'role changed'}});
  app.router.get(path,{...run,revision:13,workflowSnapshot:app.evaluate('state.workflow')});
  get('[data-windows-retry="step-2"]').click();
  get('#confirmPromptMultiline').value='counterexample';
  get('#confirmOkBtn').click();
  await settle(6);
  const posts=app.router.calls.filter(c=>c.method==='POST'&&c.path===path+'/retry');
  assert.equal(posts.length,1);
  assert.deepEqual(posts[0].body,{nodeId:'step-2',reason:'counterexample',windowsCodex:published,
    expected:{revision:12,status:'failed',attempt:3,reworkCount:1}});
  assert.equal(app.evaluate('state.activeRun.revision'),13);
});

for(const status of [200,409])test('retry refreshes the same run after a step redraw on HTTP '+status, async t=>{
  const {app,get}=await setupRoles(t);
  const run=renderRoleFailure(app,2);
  const path='/api/runs/role-run',pending=Promise.withResolvers();
  app.router.post(path+'/retry',()=>pending.promise);
  app.router.get(path,{...run,revision:13,workflowSnapshot:app.evaluate('state.workflow')});
  const target=get('[data-windows-retry="step-2"]');
  target.click();
  get('#confirmPromptMultiline').value='counterexample';
  get('#confirmOkBtn').click();
  await settle(2);
  app.evaluate('selectRunNode("step-1")');
  assert.equal(target.isConnected,false);
  pending.resolve({status,body:status===200?{}:{error:'changed'}});
  await settle(6);
  assert.equal(app.router.calls.filter(c=>c.path===path+'/retry').length,1);
  assert.equal(app.evaluate('state.activeRun.revision'),13);
});

function focusedRun(app,patch={}){
  const brief={requirementId:'R-7',revision:2,service:'example-svc',ruleVersion:'rules-1',goal:'Keep <batch> & report invalid numbers',
    acceptanceIds:['A02','B01'],allowedFiles:['lib/file.go'],baselineSha:'e'.repeat(40),focus:{version:1,
      nonGoals:['New format'],stopWhen:['A02 & B01'],supersedes:['R1/A02'],previousRunId:'previous',
      references:['log/archive'],read:{role:'test',path:'table.csv',startLine:2,endLine:4,sha256:'b'.repeat(64)}}};
  const executionContext={projectId:'one',windowsCodex:{...published,requirementId:brief.requirementId,requirementRevision:brief.revision,
    previousRunId:'previous',roles:roles.map(r=>({...r,agentVersion:2}))}};
  const windowsFocus={revision:12,currentRevision:2,current:true,exitConfirmed:true,retryTargets:['step-2'],corrections:[
    {runId:'previous',revision:2,nodeId:'step-4',attempt:2,criterion:'A02',category:'behavior',diagnosis:'empty-value',streak:1,
     evidence:'case1',change:'old change',verify:'old test',actorUserId:1,targetId:'step-2',at:'2026-12-20T12:00:00Z'}],
    attempts:[{taskId:'test-4',nodeId:'step-4',attempt:4,status:'failed',exitConfirmed:true,readVerified:true,
      readStartLine:2,readEndLine:5,readSHA256:'b'.repeat(64),testExitCode:1},
      {taskId:'test-5',nodeId:'step-4',attempt:5,status:'failed',exitConfirmed:true,testExitCode:0,readVerified:true,
      changedFiles:['lib/file.go'],candidateSha:'99'.repeat(20),instructionsSHA256:'1'.repeat(64),promptSHA256:'2'.repeat(64),
      stdinSHA256:'3'.repeat(64),stdinBytes:402,inputs:[{artifactId:'plan',sha256:'a'.repeat(64)}],
      readStartLine:2,readEndLine:4,readSHA256:'b'.repeat(64)}]};
  app.evaluate(`state.workflow.nodes[0].nodePrompt=${JSON.stringify(JSON.stringify(brief))}`);
  const run=renderRoleFailure(app,4,{executionContext,windowsFocus,...patch});
  return {...run,workflowSnapshot:app.evaluate('structuredClone(state.workflow)')};
}

test('focus evidence stays with its frozen role, requirement and attempt in either language', async t=>{
  const {app,get,set}=await setupRoles(t);
  const {windowsFocus}=focusedRun(app);
  const panel=()=>get('[data-windows-focus]');
  assert.equal(panel().querySelectorAll('.focus-panels section').length,4);
  assert.match(panel().textContent,/该次使用 R2.*当前生效 R2/);
  assert.match(panel().textContent,/Keep <batch> &/);
  assert.equal(panel().querySelector('batch'),null);
  assert.match(panel().textContent,/已提交正文.*已核实读取/);
  assert.match(panel().textContent,/仅有引用.*log\/archive/);
  assert.match(panel().textContent,/测试退出码0/);
  assert.equal(panel().querySelector('a').getAttribute('href'),'#/runs/previous');
  const before=app.router.calls.length;
  panel().querySelector('summary').click();
  set('[data-focus-attempt]','4','change');
  assert.match(panel().textContent,/test-4/);
  assert.match(panel().textContent,/未核实/);
  assert.doesNotMatch(panel().textContent,/已核实读取|test-5|99999999/);
  assert.equal(app.router.calls.length,before);
  set('[data-focus-node]','step-2','change');
  assert.equal(get('#runDetail').dataset.nodeId,'step-2');
  assert.doesNotMatch(panel().textContent,/test-5/);
  for(const invalid of [{exitConfirmed:false},{revision:11},{current:false,currentRevision:0},{current:false,currentRevision:3},{retryTargets:[]}]){
    focusedRun(app,{windowsFocus:{...windowsFocus,...invalid}});
    assert.equal(get('[data-windows-retry],[data-resume-run]'),null);
  }
  assert.match(panel().textContent,/暂无可重做/);
  app.evaluate('window.lfT=(zh,en)=>en');
  focusedRun(app,{windowsFocus:{...windowsFocus,current:false,currentRevision:3}});
  assert.match(panel().textContent,/Used R2.*Current R3/);
  assert.match(panel().textContent,/Verified read/);
  assert.equal(get('[data-windows-retry]'),null);
});

test('focus retry requires owner, a current GET, a different solution and evidence on repeated failure',async t=>{
  const {app,get,set}=await setupRoles(t);
  const run=focusedRun(app);
  const path='/api/runs/role-run',posts=()=>app.router.calls.filter(c=>c.path===path+'/retry'&&c.method==='POST');
  app.router.get(path,run);
  app.router.post(path+'/retry',{status:409,body:{error:'updated'}});
  const open=()=>{
    const target=get('[data-windows-retry="step-2"]');
    target.click();target.click();
    assert.equal(app.document.querySelectorAll('.windows-correction').length,1);
    assert.equal(get('[data-windows-retry="step-4"]'),null);
    return get('#confirmOkBtn');
  };
  const field=(key,value)=>set(`.windows-correction [name="${key}"]`,value);
  const details={criterion:'A02',category:'behavior',diagnosis:'empty-value',evidence:'case2',
    example:'A02',expected:'error',actual:'0',tried:'first',change:'use parser',verify:'rerun A02'};
  const complete=()=>{for(const [key,value] of Object.entries(details))field(key,value)};
  const ok=open();
  assert.equal(ok.disabled,true);
  complete();
  for(const [fieldName,value] of [['category','technology'],['category','dependency'],['category','scope'],
    ['evidence','case1'],['tried',''],['change','old change'],['diagnosis','invalid id']]){
    field(fieldName,value);
    assert.equal(ok.disabled,true,fieldName);
    field(fieldName,details[fieldName]);
  }
  assert.equal(ok.disabled,false);
  ok.click();
  await settle(6);
  assert.equal(posts().length,1);
  assert.deepEqual(JSON.parse(posts()[0].body.reason),details);
  assert.deepEqual(posts()[0].body.expected,{revision:12,status:'succeeded',attempt:3,reworkCount:1});
  assert.equal(posts()[0].body.windowsCodex.requirementRevision,2);
  assert.equal(get('.windows-correction'),null);
  assert.equal(get('#confirmOkBtn').disabled,false);
  app.router.get(path,{...run,revision:13});
  open();complete();ok.click();
  await settle(6);
  assert.equal(posts().length,1);
  assert.equal(get('[data-windows-retry]'),null);
  app.evaluate('state.currentUser={id:2}');
  focusedRun(app);
  assert.equal(get('[data-windows-retry]'),null);
});

test('focus cancellation is bound to the active revision and only requests a stop once',async t=>{
  const {app,get}=await setupRoles(t);
  const {nodes}=renderRoleFailure(app,4);
  Object.assign(nodes['step-4'],{status:'running',error:''});
  const run=focusedRun(app,{status:'running',nodes});
  const path='/api/runs/role-run';
  app.router.post(path+'/cancel',{status:409,body:{error:'stale request'}});
  app.router.get(path,{...run,revision:13,status:'cancelled',
    windowsFocus:{...run.windowsFocus,revision:13,exitConfirmed:false,retryTargets:[]}});
  const button=get('[data-cancel-run]');
  button.click();button.click();
  get('#confirmOkBtn').click();
  await settle(6);
  const calls=app.router.calls.filter(c=>c.path===path+'/cancel');
  assert.equal(calls.length,1);
  assert.deepEqual(calls[0].body,{expected:{revision:12}});
  assert.match(get('[data-windows-focus]').textContent,/退出未确认/);
  assert.equal(get('[data-cancel-run]'),null);
  app.evaluate('state.currentUser={id:2}');
  focusedRun(app,{status:'running',nodes});
  assert.equal(get('[data-cancel-run]').disabled,true);
});

for(const [status,step] of [['queued','pending'],['running','running'],['waiting','waiting_approval']])
test(`the owner can cancel after a draft edit with the exact run revision (${status})`,async t=>{
  const {app,get}=await setupRoles(t);
  const {nodes,windowsFocus}=focusedRun(app);
  const view={...windowsFocus,current:false,currentRevision:0,exitConfirmed:false,retryTargets:[],attempts:[]};
  Object.assign(nodes['step-4'],{status:step,error:''});
  const active={status,nodes,windowsFocus:view};
  const button=()=>get('[data-cancel-run]');
  focusedRun(app,{...active,windowsFocus:{...view,revision:11}});
  assert.equal(button().disabled,true);
  app.evaluate('state.currentUser={id:2}');
  focusedRun(app,active);
  assert.equal(button().disabled,true);
  app.evaluate('state.currentUser={id:1}');
  const run=focusedRun(app,active);
  const path='/api/runs/role-run';
  app.router.post(path+'/cancel',{ok:true});
  app.router.get(path,{...run,revision:13,status:'cancelled',windowsFocus:{...view,revision:13}});
  assert.equal(button().disabled,false);
  assert.equal(app.evaluate('windowsFocusFresh(state.activeRun)'),false);
  assert.equal(get('[data-windows-retry],[data-resume-run]'),null);
  button().click();
  get('#confirmOkBtn').click();
  await settle(6);
  const calls=app.router.calls.filter(c=>c.path===path+'/cancel');
  assert.deepEqual(calls.map(c=>[c.method,c.body]),[['POST',{expected:{revision:12}}]]);
  assert.equal(button(),null);
});

test('focus cancellation after a draft edit stays visible until the run settles',async t=>{
  const {app,get}=await setupRoles(t);
  const {nodes,windowsFocus}=focusedRun(app);
  Object.assign(nodes['step-4'],{status:'running',error:''});
  const view={...windowsFocus,current:false,currentRevision:0,exitConfirmed:false,retryTargets:[],attempts:[]};
  const run=focusedRun(app,{status:'running',nodes,windowsFocus:view});
  const path='/api/runs/role-run',button=()=>get('[data-cancel-run]');
  const notice=()=>get('[data-windows-focus] .focus-blocker')?.textContent||'';
  const stopping={...run,revision:13,cancelRequested:true,windowsFocus:{...view,revision:13}};
  app.router.post(path+'/cancel',{ok:true});
  app.router.get(path,stopping);
  assert.match(notice(),/^当前修订已变化或未确认.*重新发布/);
  button().click();button().click();
  get('#confirmOkBtn').click();
  await settle(6);
  assert.match(notice(),/^已请求取消.*退出未确认.*机主.*工作区.*当前修订已变化或未确认/);
  assert.doesNotMatch(notice(),/重新发布|退出已确认/);
  assert.equal(button().disabled,true);
  button().click();
  assert.equal(get('#confirmModal.open,[data-windows-retry],[data-resume-run]'),null);
  app.evaluate('window.lfT=(zh,en)=>en;renderRunDetail(state.activeRun)');
  assert.match(notice(),/^Cancellation requested.*Exit unconfirmed.*owner.*workspace.*Revision changed or unconfirmed/);

  const settled={...stopping,status:'cancelled',revision:14,windowsFocus:{...view,revision:14},
    nodes:{...nodes,'step-4':{...nodes['step-4'],status:'cancelled'}}};
  app.router.get(path,settled);
  await app.evaluate("loadSelectedRunDetail('role-run')");
  assert.match(notice(),/^Exit unconfirmed.*Revision changed or unconfirmed/);
  assert.doesNotMatch(notice(),/Cancellation requested|republish/);
  assert.equal(get('[data-cancel-run],[data-windows-retry],[data-resume-run]'),null);
  const writes=app.router.calls.filter(c=>c.method==='POST'&&c.path.startsWith(path+'/'));
  assert.deepEqual(writes.map(c=>[c.path,c.body]),[[path+'/cancel',{expected:{revision:12}}]]);
});

test('focus cancellation messages require matching evidence and respect confirmed exit',async t=>{
  const {app,get}=await setupRoles(t);
  const {windowsFocus}=focusedRun(app);
  const notice=(status,view)=>{
    focusedRun(app,{status,cancelRequested:true,windowsFocus:view});
    return get('[data-windows-focus] .focus-blocker')?.textContent||'';
  };
  const active={...windowsFocus,exitConfirmed:false,retryTargets:[],attempts:[]};
  assert.match(notice('running',{...active,revision:11}),/^证据待更新/);
  assert.match(notice('running',active),/^已请求取消.*退出未确认/);
  assert.equal(notice('cancelled',windowsFocus),'');
  assert.match(notice('cancelled',{...windowsFocus,current:false,currentRevision:0}),/^当前修订已变化或未确认.*重新发布/);
  assert.match(notice('failed',windowsFocus),/^暂无可重做节点/);
  assert.equal(get('[data-windows-retry],[data-resume-run]'),null);
});

test('focus cancellation rejects invalid revisions and rechecks the active run after confirmation',async t=>{
  const {app,get}=await setupRoles(t);
  const {nodes,windowsFocus}=focusedRun(app);
  const running={...nodes['step-4'],status:'running',error:''};
  const active={status:'running',nodes:{...nodes,'step-4':running}};
  const path='/api/runs/role-run';
  for(const revision of [0,-1,1.5,Number.MAX_SAFE_INTEGER+1]){
    focusedRun(app,{...active,revision,windowsFocus:{...windowsFocus,revision}});
    assert.equal(get('[data-cancel-run]').disabled,true,String(revision));
  }
  // Restoring the failed step while status is still running means the run is settling.
  for(const change of [{nodes},{status:'failed'},{status:'unknown'},{cancelRequested:true},{revision:13,windowsFocus:{...windowsFocus,revision:13}}]){
    const run=focusedRun(app,active);
    app.router.get(path,{...run,revision:14,status:'cancelled',windowsFocus:{...windowsFocus,revision:14}});
    get('[data-cancel-run]').click();
    app.evaluate(`Object.assign(state.activeRun,${JSON.stringify(change)})`);
    get('#confirmOkBtn').click();
    await settle(6);
    assert.equal(app.router.calls.some(c=>c.path===path+'/cancel'),false,JSON.stringify(change));
    assert.equal(app.evaluate('state.activeRun.revision'),14);
  }
});

test('a pending reset does not inherit the previous attempt evidence until history is selected',async t=>{
  const {app,get,set}=await setupRoles(t);
  const {nodes}=renderRoleFailure(app,4);
  Object.assign(nodes['step-4'],{status:'pending',error:''});
  focusedRun(app,{status:'running',nodes});
  const panel=()=>get('[data-windows-focus]');
  assert.equal(get('[data-focus-attempt]').value,'0');
  assert.match(panel().textContent,/待执行/);
  assert.doesNotMatch(panel().textContent,/已核实读取|test-5|999999999999|测试退出码0/);
  set('[data-focus-attempt]','5','change');
  assert.match(get('[data-focus-attempt]').selectedOptions[0].textContent,/历史/);
  assert.match(panel().textContent,/已核实读取/);
  assert.match(panel().textContent,/test-5/);
  assert.match(panel().textContent,/测试退出码0/);
});
