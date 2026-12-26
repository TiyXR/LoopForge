const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const code = fs.readFileSync(require('node:path').join(__dirname, 'app/runners.js'), 'utf8');
function extract(name) {
  const start = code.indexOf(`function ${name}(`);
  assert.ok(start >= 0, name);
  return code.slice(start, code.indexOf('\n}', start) + 2);
}

const context = {state: {minRunnerVersion: '0.8.0'}, lfT: zh => zh};
vm.createContext(context);
vm.runInContext(extract('runnerVersionAtLeast') + extract('runnerDefaultBlocker'), context);
const blocker = r => context.runnerDefaultBlocker(r);

assert.equal(blocker({status: 'online', runnerVersion: '0.8.0'}), '');
assert.match(blocker({os: 'windows', status: 'online', runnerVersion: '0.13.9'}), /手动指定/);
context.runnerCLILabels = {codex: 'Codex'};
context.escapeHTML = s => s;
context.state.currentUser = {id: 1};
context.runnerRuntimeTests = new Set();
vm.runInContext(extract('windowsCodexOwner') + extract('windowsCodexCapability') + extract('windowsCodexSupportsRoles') + extract('canProbeWindowsCodex') + extract('windowsCodexReady') + extract('runnerRuntimeHTML'), context);
const row = (status, runtimeStatus) => context.runnerRuntimeHTML({os: 'windows', status}, {provider: 'codex', status: runtimeStatus, binaryPath: 'codex.exe'}, false);
assert.match(row('online', 'offline'), /已发现，尚不可执行/);
assert.match(row('offline', 'online'), /尚不可执行/);
assert.match(row('online', 'online'), /尚不可执行/);
const rt = {provider: 'codex', status: 'online', authMode: 'local', version: '0.179.0',
  windowsIdentity: {accountAlias: 'a'.repeat(24), workspaceAlias: 'b'.repeat(24)}, capabilities: ['windows_codex_loop_v1']};
const machine = {id: 'm', os: 'windows', arch: 'amd64', status: 'online', ownerUserId: 1, runnerVersion: '0.13.10', runtimes: [rt]};
assert.match(context.runnerRuntimeHTML(machine, rt, false), /仅限单次只读/);
const multi = { ...machine, runnerVersion: '0.13.12', runtimes: [{ ...rt, capabilities: ['windows_codex_loop_v2'] }] };
assert.equal(context.windowsCodexReady(multi), true);
assert.equal(context.windowsCodexReady({ ...multi, runnerVersion: '0.13.11' }), false);
assert.match(context.runnerRuntimeHTML(multi, multi.runtimes[0], false), /支持多角色/);
const parallel = { ...machine, runnerVersion: '0.13.13', runtimes: [{ ...rt, capabilities: ['windows_codex_loop_v3'] }] };
assert.equal(context.windowsCodexReady(parallel), true);
assert.match(context.runnerRuntimeHTML(parallel, parallel.runtimes[0], false), /支持多角色/);
assert.equal(context.windowsCodexReady({ ...parallel, runtimes: multi.runtimes }), false);
assert.equal(context.windowsCodexReady({ ...multi, runtimes: parallel.runtimes }), false);
assert.equal(context.windowsCodexReady({ ...parallel, runnerVersion: '0.13.14' }), false);
const unprobed = { provider: 'codex', status: 'offline', authMode: 'local' };
assert.equal(context.canProbeWindowsCodex({ ...parallel, runtimes: [unprobed] }), true);
assert.equal(context.windowsCodexReady({ ...parallel, runtimes: [unprobed] }), false);
assert.equal(context.canProbeWindowsCodex({ ...multi, runtimes: [unprobed] }), true);
assert.equal(context.windowsCodexReady({ ...multi, runtimes: [unprobed] }), false);
assert.equal(context.windowsCodexReady({ ...multi, runtimes: [rt] }), false);
assert.equal(context.windowsCodexReady({ ...machine, runtimes: multi.runtimes }), false);
assert.equal(context.canProbeWindowsCodex({ ...multi, runtimes: [{ ...unprobed, windowsIdentity: rt.windowsIdentity }] }), false);
assert.equal(context.windowsCodexReady({ ...multi, runtimes: [{ ...multi.runtimes[0], capabilities: ['windows_codex_loop_v2','windows_codex_loop_v1'] }] }), false);
assert.doesNotMatch(context.runnerRuntimeHTML(machine, rt, true), /aaaaaaaaaaaaaaaaaaaaaaaa|data-windows-codex-probe/);
for (const drift of [{runnerVersion:'0.13.9'},{runnerVersion:'0.13.12'},{arch:'arm64'}]) {
  const row = context.runnerRuntimeHTML({...machine,...drift}, rt, false);
  assert.match(row, /尚不可执行/);
  assert.match(row, /data-windows-codex-probe="m" disabled/);
}
for (const change of [{version:'0.178.0'},{version:'0.180.0'},{capabilities:['windows_codex_loop_v1','other']},{windowsIdentity:{accountAlias:'invalid'}}]) {
  assert.equal(context.windowsCodexReady({...machine,runtimes:[{...rt,...change}]}),false);
}
assert.match(context.runnerRuntimeHTML({...machine, runtimes: [{...rt, capabilities: ['windows_codex_catalog_v1']}]}, rt, false), /尚不可执行/);
assert.doesNotMatch(row('online', 'offline'), /checkbox|select|data-runner-runtime-menu/);
context.lfT = (_, en) => en;
assert.match(row('online', 'offline'), /execution unavailable/);
context.lfT = zh => zh;
assert.equal(blocker({status: 'online', runnerVersion: 'v0.9.2'}), '');
assert.equal(blocker({status: 'offline', runnerVersion: '0.9.2'}), '机器离线');
assert.match(blocker({status: 'online', runnerVersion: '0.1.0'}), /0\.1\.0 过低，需升级至 0\.8\.0/);
assert.match(blocker({status: 'online', runnerVersion: ''}), /未知 过低/);
assert.match(blocker({status: 'online', runnerVersion: 'dev'}), /过低/);
// Before GET /api/runners/default answers, only the offline rule applies.
context.state.minRunnerVersion = '';
assert.equal(blocker({status: 'online', runnerVersion: '0.1.0'}), '');

assert.ok(code.includes('${defaultBlocker?`disabled title='), 'set-default button must use runnerDefaultBlocker');
assert.ok(code.includes("Runner ${escapeHTML(r.runnerVersion||lfT('未知','unknown'))}"), 'card shows the runner version');
console.log('runner default rule ok');
