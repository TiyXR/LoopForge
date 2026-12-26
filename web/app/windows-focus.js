// The brief is frozen in the requirements step. Never substitute today's
// workflow definition or a later attempt for a missing historical receipt.
function windowsFocusBrief(run){
  const selection=run?.executionContext?.windowsCodex;
  if(!selection?.roleSetSHA256)return null;
  const id=selection.roles?.find(role=>role.key==='requirements')?.nodeId;
  const prompt=run.workflowSnapshot?.nodes?.find(node=>node.id===id)?.nodePrompt;
  try{
    const brief=JSON.parse(prompt);
    if(brief.focus?.version===1&&(!selection.requirementId||
      (brief.requirementId===selection.requirementId&&brief.revision===selection.requirementRevision)))return brief;
  }catch{}
  return null;
}
function windowsFocusRun(run){
  return Boolean(run?.executionContext?.windowsCodex?.requirementId||run?.windowsFocus||windowsFocusBrief(run));
}
function windowsFocusFresh(run){
  const view=run.windowsFocus;
  return !!view&&view.revision===run.revision&&view.current===true&&view.currentRevision===windowsFocusBrief(run)?.revision;
}
// Cancellation stops this exact run even if a new workflow draft exists.
// Reactivation still requires the current published brief.
function windowsFocusCanCancel(run){
  const owner=run?.executionContext?.windowsCodex?.ownerUserId;
  return !!owner&&owner===state.currentUser?.id&&!run.cancelRequested&&
    Number.isSafeInteger(run.revision)&&run.revision>0&&run.windowsFocus?.revision===run.revision&&
    ['queued','running','waiting'].includes(run.status)&&runFailurePhase(run)!=='settling';
}
function windowsFocusBlocked(run){
  const view=run.windowsFocus,owner=run.executionContext.windowsCodex.ownerUserId;
  if(!windowsFocusBrief(run))return lfT('缺少本次简报，请机主核对发布版本。','Brief missing. Ask the owner to check the published version.');
  if(!view||view.revision!==run.revision)return lfT('证据待更新，请重新核对。','Evidence needs updating. Check the status again.');
  const revisionHint=windowsFocusFresh(run)?'':lfT('当前修订已变化或未确认。','Revision changed or unconfirmed.');
  const finished=runWatchFinished(run),stopping=!finished&&run.cancelRequested;
  if(stopping||(finished&&!view.exitConfirmed)){
    const progress=stopping?
      lfT('已请求取消，退出未确认。请机主核实进程退出和工作区。','Cancellation requested. Exit unconfirmed. The owner must check process exit and the workspace.'):
      lfT('退出未确认，请机主检查原任务和工作区。','Exit unconfirmed. The owner must check the original task and workspace.');
    return revisionHint?`${progress} ${revisionHint}`:progress;
  }
  if(revisionHint)return revisionHint+lfT('请机主复核基线，重新发布并预检。',' The owner must check the baseline, republish and preflight.');
  if(run.status==='failed'&&owner!==state.currentUser?.id)return lfT('等待机主核实反例并确认重做。','Waiting for the owner to verify the example and confirm a retry.');
  if(run.status==='failed'&&(run.cancelRequested||!view.retryTargets?.length||runWorkspaceReclaimed(run)))
    return lfT('暂无可重做节点。请机主核对规则、候选和工作区，必要时重新预检。','No retry available. The owner must check the rules, candidate and workspace, then preflight if needed.');
  if(run.status==='failed')return lfT('核对失败反例与新依据后，可用新会话重做。','Check the counterexample and new evidence before retrying in a fresh session.');
  return '';
}
function windowsFocusList(values){
  return escapeHTML(values?.join(' · ')||'—');
}
function windowsFocusFields(rows){
  return `<dl>${rows.filter(([,value])=>value!=null&&value!=='').map(([name,value])=>
    `<dt>${name}</dt><dd>${escapeHTML(value)}</dd>`).join('')}</dl>`;
}
function windowsFocusInputs(run,brief,role,receipt){
  const read=brief.focus.read,needed=read&&read.role===role.key;
  const submitted=receipt?.instructionsSHA256&&receipt.promptSHA256&&receipt.stdinSHA256&&receipt.stdinBytes>0;
  const matched=needed&&receipt?.readVerified===true&&receipt.readSHA256===read.sha256&&
    receipt.readStartLine===read.startLine&&receipt.readEndLine===read.endLine;
  const inputs=receipt?.inputs||[];
  const required={requirements:0,design:1,development:2,test:2,review:receipt?.candidateSha===brief.baselineSha?2:3}[role.key];
  const count=new Set(inputs.filter(item=>item.artifactId&&item.sha256).map(item=>item.artifactId)).size;
  const body=submitted?lfT('已提交正文','Body submitted'):lfT('未核实 · 缺少完整提交回执','Unverified · submission receipt incomplete');
  const checked=matched?lfT('已核实读取','Verified read'):needed?lfT('未核实 · 缺少匹配的范围与摘要','Unverified · no matching range and digest'):
    lfT('本角色未指定受控读取','No controlled read specified for this role');
  const links=inputs.map(input=>{
    const artifact=run.artifacts?.find(a=>a.id===input.artifactId);
    const label=artifact?`<button type="button" class="button ghost small" data-focus-artifact="${escapeHTML(artifact.id)}">${escapeHTML(artifact.name||artifact.id)}</button>`:escapeHTML(input.artifactId);
    return `<li>${label} <code>${escapeHTML(input.sha256||'—')}</code></li>`;
  }).join('');
  return `<p>${body} · ${checked}</p>
    <p>${lfT('交接材料','Handoffs')} · ${count} / ${required} ${count<required?lfT('待核实','unconfirmed'):''}</p>
    <p>${lfT('仅有引用','References only')} · ${windowsFocusList(brief.focus.references)}</p>
    <details><summary>${lfT('输入来源与摘要','Sources and digests')} (${inputs.length})</summary>
      ${windowsFocusFields([
        [lfT('角色指令','Instructions'),receipt?.instructionsSHA256],
        [lfT('任务简报','Brief'),receipt?.promptSHA256],
        ['stdin',receipt?.stdinSHA256&&`${receipt.stdinBytes} B · ${receipt.stdinSHA256}`],
        [lfT('指定范围','Requested range'),needed?`${read.path} · L${read.startLine}–${read.endLine} · ${read.sha256}`:null],
        [lfT('读取回执','Read receipt'),receipt?.readSHA256]
      ])}
      ${links?`<ul>${links}</ul>`:''}
      <p>${lfT('查看原始产物不会向会话补发正文。','Viewing an original artifact does not send it to the session.')}</p>
    </details>`;
}
function windowsCorrectionsHTML(run,brief){
  const previous=brief.focus.previousRunId;
  const history=run.windowsFocus?.corrections||[];
  const link=id=>`<a href="${escapeHTML(runViewHash(id))}">${escapeHTML(id)}</a>`;
  return `${previous?`<p>${lfT('前次运行','Previous run')} · ${link(previous)}</p>`:''}
    ${history.length?`<ol>${history.map(row=>`<li>
      <details><summary>${escapeHTML(`${row.criterion} · ${row.diagnosis} ×${row.streak}`)}</summary>
        ${row.runId&&row.runId!==run.id?link(row.runId):''}
        ${windowsFocusFields([
          [lfT('时间','Time'),row.at&&new Date(row.at).toLocaleString()],
          [lfT('机主','Owner'),row.actorUserId&&`#${row.actorUserId}`],
          [lfT('需求修订','Revision'),row.revision&&`R${row.revision}`],
          [lfT('任务','Task'),row.taskId],
          [lfT('候选','Candidate'),row.candidateSha],
          [lfT('来源','From'),`${row.nodeId} #${row.attempt} · ${row.category}`],
          [lfT('重做起点','Retry from'),row.targetAttempt?`${row.targetId} #${row.targetAttempt}`:row.targetId],
          [lfT('最小反例','Minimal example'),row.example],
          [lfT('预期','Expected'),row.expected],
          [lfT('实得','Actual'),row.actual],
          [lfT('已试方法','Tried'),row.tried],
          [lfT('依据','Evidence'),row.evidence],
          [lfT('调整方案','Change'),row.change],
          [lfT('复验','Verification'),row.verify]
        ])}
      </details></li>`).join('')}</ol>`:
      `<p>${lfT('暂无定向重做记录','No targeted retries recorded')}</p>`}
    ${brief.focus.supersedes?.length?`<p>${lfT('已替代','Superseded')} · ${windowsFocusList(brief.focus.supersedes)}</p>`:''}`;
}
function windowsFocusHTML(run,selectedAttempt){
  const brief=windowsFocusBrief(run);
  if(!brief)return `<p>${windowsFocusBlocked(run)}</p>`;
  const view=run.windowsFocus,selection=run.executionContext.windowsCodex;
  const role=selection.roles.find(r=>r.nodeId===state.selectedRunNode)||selection.roles[0];
  const node=run.nodes?.[role.nodeId]||{},pending=node.status==='pending';
  // A reset step keeps the previous attempt number until it starts again.
  const current=pending?0:node.attempt||0;
  const attempts=(view?.attempts||[]).filter(item=>item.nodeId===role.nodeId);
  const numbers=[current,...new Set(attempts.map(item=>item.attempt).filter(n=>n&&n!==current).sort((a,b)=>b-a))];
  const attempt=numbers.includes(selectedAttempt)?selectedAttempt:current;
  const receipt=attempt?attempts.find(item=>item.attempt===attempt):null,historical=current!==attempt;
  const exit=receipt?.exitConfirmed===true?lfT('退出已确认','Exit confirmed'):lfT('退出未确认','Exit unconfirmed');
  const status=historical?receipt?.status:node.status;
  const statusName=({pending:lfT('待执行','Pending'),running:lfT('运行中','Running'),failed:lfT('失败','Failed'),
    succeeded:lfT('完成','Succeeded'),cancelled:lfT('已取消','Cancelled'),skipped:lfT('已跳过','Skipped')})[status]||status;
  const required=lfT(`该次使用 R${brief.revision}`,`Used R${brief.revision}`);
  const effective=view?.currentRevision?lfT(`当前生效 R${view.currentRevision}`,`Current R${view.currentRevision}`):
    lfT('生效修订未核实','Effective revision unverified');
  const blocker=windowsFocusBlocked(run);
  const decision=run.artifacts?.find(item=>item.name==='design'&&!item.stale);
  const selected=val=>val?' selected':'';
  return `<div class="focus-toolbar">
      <b>${escapeHTML(brief.requirementId)} · ${escapeHTML(required)} · ${escapeHTML(effective)}</b>
      <select aria-label="${lfT('角色节点','Role step')}" data-focus-node>
        ${selection.roles.map(item=>`<option value="${escapeHTML(item.nodeId)}"${selected(item.nodeId===role.nodeId)}>${windowsRoleName(item.key)} · ${escapeHTML(item.nodeId)}</option>`).join('')}
      </select>
      <select aria-label="${lfT('执行尝试','Attempt')}" data-focus-attempt>
        ${numbers.map(n=>`<option value="${n}"${selected(n===attempt)}>${n===current?'':lfT('历史 · ','History · ')}${n?lfT(`第 ${n} 次`,`Attempt ${n}`):lfT('待执行','Pending')}</option>`).join('')}
      </select>
      <button type="button" class="button ghost small" data-focus-refresh>${lfT('核对状态','Check status')}</button>
    </div>
    <div class="focus-panels">
      <section><h3>${view?.current===false?lfT('该次目标','Goal at the time'):lfT('当前目标','Current goal')} · ${escapeHTML(brief.service)}</h3>
        <p>${escapeHTML(brief.goal)}</p><p>${lfT('验收','Acceptance')} · ${windowsFocusList(brief.acceptanceIds)}</p>
        <p>${lfT('完成条件','Stop when')} · ${windowsFocusList(brief.focus.stopWhen)}</p>
        <details><summary>${lfT('目标边界与规则','Scope and rules')}</summary>
          ${decision?`<button class="button ghost small" type="button" data-focus-artifact="${escapeHTML(decision.id)}">${lfT('查看设计决定','View design decision')}</button>`:''}
          ${windowsFocusFields([
            [lfT('非目标','Non-goals'),brief.focus.nonGoals?.join(' · ')],
            [lfT('允许修改','Allowed files'),brief.allowedFiles?.join(' · ')||'—'],
            [lfT('允许依赖','Allowed dependencies'),brief.dependencies?.join(' · ')||'—'],
            [lfT('规则版本','Rule version'),brief.ruleVersion],
            [lfT('基线','Baseline'),brief.baselineSha]
          ])}
        </details>
      </section>
      <section><h3>${lfT('执行状态','Execution status')}</h3>
        <p>${windowsRoleName(role.key)} v${role.agentVersion} · ${escapeHTML(statusName||'—')} · ${lfT('机主','Owner')} #${selection.ownerUserId}</p>
        ${historical?'':`<p>${escapeHTML(String(node.error||node.gateResult?.reason||node.activity||'').split(/\r?\n/)[0].slice(0,180))}</p>`}
        ${blocker?`<p class="focus-blocker">${blocker}</p>`:''}
        ${attempt?`<p>${exit} · ${lfT('候选','Candidate')} <code>${escapeHTML(receipt?.candidateSha?.slice(0,12)||'—')}</code></p>`:''}
        <details><summary>${lfT('任务与实测','Task and test results')}</summary>
          ${windowsFocusFields([
            [lfT('任务','Task'),receipt?.taskId||'—'],
            [lfT('候选','Candidate'),receipt?.candidateSha||'—'],
            [lfT('实际修改','Changed files'),receipt?.changedFiles?.join(' · ')||'—'],
            [lfT('测试退出码','Test exit code'),receipt?.testExitCode??'—']
          ])}
        </details>
      </section>
      <section><h3>${lfT('输入资料','Inputs')}</h3>${windowsFocusInputs(run,brief,role,receipt)}</section>
      <section><h3>${lfT('纠正记录','Corrections')}</h3>${windowsCorrectionsHTML(run,brief)}</section>
    </div>`;
}
function paintWindowsFocus(host,run){
  if(!windowsFocusRun(run))return;
  const cancel=host.querySelector('[data-cancel-run]');
  if(cancel)cancel.disabled=focusCancelPending.has(run.id)||!windowsFocusCanCancel(run);
  let panel=host.querySelector('[data-windows-focus]');
  if(!panel){
    panel=document.createElement('section');
    panel.dataset.windowsFocus='';
    panel.dataset.i18nSkip='';
    host.querySelector('.run-detail-header')?.after(panel);
  }
  const render=attempt=>{
    const html=windowsFocusHTML(run,attempt);
    if(panel._content===html)return;
    const expanded=[...panel.querySelectorAll('details')].map(item=>item.open);
    panel.innerHTML=html;
    panel._content=html;
    panel.querySelectorAll('details').forEach((item,index)=>item.open=!!expanded[index]);
    const steps=panel.querySelector('[data-focus-node]'),attempts=panel.querySelector('[data-focus-attempt]');
    if(!steps)return;
    steps.onchange=()=>{
      state.selectedRunNode=steps.value;
      state.runNodeProtoIndex=0;
      state.runLogs=null;
      state.runTelemetry=null;
      renderRunDetail(state.activeRun);
    };
    attempts.onchange=()=>{
      panel._history=attempts.selectedIndex>0?Number(attempts.value):undefined;
      render(panel._history);
    };
    panel.querySelector('[data-focus-refresh]').onclick=()=>loadSelectedRunDetail(run.id);
    panel.querySelectorAll('[data-focus-artifact]').forEach(button=>button.onclick=()=>previewArtifact(run,button.dataset.focusArtifact,button));
  };
  render(panel._history);
}

function promptWindowsCorrection(run,target,options){
  return afOpenDialog(modal=>{
    const categories={
      behavior:lfT('业务行为','Behavior'),execution:lfT('执行环境','Execution'),
      dependency:lfT('增加依赖','Dependency'),scope:lfT('修改范围','Scope'),
      technology:lfT('改变技术路线','Technology change'),drift:lfT('目标偏离','Drift')
    };
    const criteria=windowsFocusBrief(run).acceptanceIds;
    const fields=[
      ['criterion',lfT('验收条件','Criterion'),Object.fromEntries(criteria.map(id=>[id,id]))],
      ['category',lfT('失败类别','Failure category'),categories],
      ['diagnosis',lfT('故障编号','Diagnostic ID')],['evidence',lfT('新依据编号','New evidence ID')],
      ['example',lfT('最小反例','Minimal example')],['expected',lfT('预期','Expected')],
      ['actual',lfT('实得','Actual')],['tried',lfT('已试方法（首次可选）','Tried (optional on first failure)')],
      ['change',lfT('拟改变的方案','Proposed change')],['verify',lfT('复验方法','Verification')]
    ];
    const form=document.createElement('form');
    form.className='windows-correction';
    form.dataset.i18nSkip='';
    form.autocomplete='off';
    form.innerHTML=fields.map(([key,label,choices])=>`<label>${label}${choices?
      `<select name="${key}" class="input">${Object.entries(choices).map(([id,text])=>`<option value="${escapeHTML(id)}">${escapeHTML(text)}</option>`).join('')}</select>`:
      `<input class="input" name="${key}" type="text">`}</label>`).join('')+'<p role="status"></p>';
    const ok=$('#confirmOkBtn');
    ok.closest('.confirm-modal-footer').before(form);
    ok.className='button primary';
    ok.textContent=lfT('确认用新会话重做','Confirm fresh retry');
    $('#confirmTitle').textContent=options.title;
    $('#confirmMessage').setAttribute('data-i18n-data','');
    $('#confirmMessage').textContent=options.message;
    setConfirmIcon('info','edit');
    form.onsubmit=event=>event.preventDefault();
    const read=()=>Object.fromEntries([...new FormData(form)].map(([key,value])=>[key,value.trim()]));
    const validate=()=>{
      const values=read(),{category,criterion,diagnosis,evidence,change,tried}=values;
      const same=(a,b)=>a.trim().toLowerCase()===b.trim().toLowerCase();
      const history=run.windowsFocus.corrections||[];
      let repeats=false;
      for(let i=history.length-1;i>=0;i--){
        const previous=history[i];
        if(previous.revision!==run.windowsFocus.currentRevision||previous.category!==category||
          previous.criterion!==criterion||!same(previous.diagnosis,diagnosis))break;
        if(!tried||same(previous.evidence,evidence)||same(previous.change,change))repeats=true;
      }
      let reason='';
      if(category==='technology')reason=lfT('技术路线需由用户决定，请先返回设计。','Ask the user to decide on the technology change before returning to design.');
      else if(['dependency','scope'].includes(category)&&target.key!=='design')reason=lfT('依赖或范围变化只能退回设计。','Dependency and scope changes require a return to design.');
      else if(repeats)reason=lfT('同因再次失败，请补充已试方法、新依据和不同方案。','Repeated failure. List prior attempts, new evidence and a different approach.');
      else if(Object.entries(values).some(([key,value])=>key!=='tried'&&!value))reason=lfT('请填写反例和修复依据。编号使用英文字母、数字和短横线。','Provide the counterexample and evidence. Use letters, digits and hyphens for IDs.');
      else if(same(diagnosis,'unknown')||![diagnosis,evidence].every(id=>id.split('/').every(part=>/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(part))))reason=lfT('请核对故障编号和依据编号。','Check diagnostic and evidence IDs.');
      else if(JSON.stringify(values).includes('{{'))reason=lfT('反例不能包含模板占位符。','Remove template placeholders from the example.');
      else if(new Blob([JSON.stringify(values)]).size>4000)reason=lfT('请缩短内容，合计最多 4000 个 UTF-8 字节。','Shorten the entry to 4000 UTF-8 bytes.');
      form.querySelector('[role="status"]').textContent=reason;
      ok.disabled=!!reason;
    };
    form.oninput=form.onchange=validate;
    validate();
    return {focus:form.elements.criterion,value:confirmed=>{
      const result=confirmed&&!ok.disabled?JSON.stringify(read()):null;
      ok.disabled=false;
      form.remove();
      return result;
    }};
  });
}
const focusCancelPending=new Set();
async function cancelWindowsFocus(run,button){
  const {id,revision}=run;
  if(button.disabled||focusCancelPending.has(id)||!windowsFocusCanCancel(run))return;
  focusCancelPending.add(id);
  button.disabled=true;
  try{
    const confirmed=await afConfirm({
      title:lfT('请求取消本次运行','Request cancellation'),
      message:lfT('将阻止后续节点。退出须由机主核实，已写文件会保留。','Blocks downstream steps. The owner must verify exit. Existing edits are kept.'),
      danger:true,confirmText:lfT('请求取消','Request cancellation')
    });
    if(!confirmed||state.selectedRun!==id)return;
    if(button.isConnected&&state.activeRun?.id===id&&state.activeRun.revision===revision&&windowsFocusCanCancel(state.activeRun)){
      try{
        await api(`/api/runs/${encodeURIComponent(id)}/cancel`,{method:'POST',body:JSON.stringify({expected:{revision}})});
      }catch(error){if(state.selectedRun===id)toast(error.message,'err')}
    }
    if(state.selectedRun===id)await loadSelectedRunDetail(id);
  }finally{
    focusCancelPending.delete(id);
    if(state.selectedRun===id&&state.activeRun?.id===id)paintWindowsFocus($('#runDetail'),state.activeRun);
  }
}
