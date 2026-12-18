import {api} from './api.js';
import {errorText} from './errors.js';

// Text from a repository or server is never inserted as HTML.
function node(tag,text,cls) {
  const e=document.createElement(tag); if (text!=null) e.textContent=text; if (cls) e.className=cls; return e;
}
function action(label,fn,cls='button quiet') {
  const b=node('button',label,cls); b.type='button'; b.onclick=fn; return b;
}
function notice(slot,description,kind='') {slot.textContent=description;slot.dataset.kind=kind;}
function failure(error) {
  const extra={403:'Проверьте доступ токена и разрешение для этого чата.',409:'Обновите состояние и проверьте результат перед повтором.',502:'Проверьте результат на GitHub перед повтором.'};
  return [errorText(error),extra[error.status],error.code].filter(Boolean).join(' ');
}
const routes=id=>'/chats/'+encodeURIComponent(id);
const sandboxMounts=new WeakMap();
export function mountSandboxPreferences(root,id) {
  const instance={};sandboxMounts.set(root,instance);
  const endpoint=routes(id)+'/sandbox/preferences';
  let serial=0;
  async function load(saved=false) {
    const n=++serial;
    root.replaceChildren(node('p','Читаем настройки песочницы…','muted'));
    const live=()=>root.isConnected && sandboxMounts.get(root)===instance && n===serial;
    try {
      const current=await api(endpoint); if (!live()) return;
      if (!['confirm','auto'].includes(current?.approval) || !['offline','artifacts'].includes(current?.network)) throw new Error('Сервер не вернул режим песочницы.');
      root.innerHTML=`<form class="settings-form chat-permissions"><h4>Как агент запускает команды</h4>
        <p data-current class="muted" role="status"></p><label>Запуск команд в этом чате <select name="approval"><option value="confirm">Спрашивать перед запуском</option><option value="auto">Автоматически</option></select></label>
        <label>Сеть песочницы <select name="network"><option value="offline">Без сети</option><option value="artifacts">Только выбранные зависимости</option></select></label>
        <small class="muted" data-network></small><fieldset hidden><legend>Разрешённые зависимости</legend></fieldset>
        <small class="muted">В автоматическом режиме агент сможет запускать Bash и Python в песочнице этого чата без запроса. Для отмены выберите «Спрашивать перед запуском» и сохраните.</small>
        <div><button type="submit" class="button">Сохранить режимы</button></div><p class="feedback" aria-live="polite"></p></form>`;
      const form=root.querySelector('form'), {approval,network}=form.elements, sources=root.querySelector('fieldset'), msg=root.querySelector('.feedback');
      approval.value=current.approval; network.value=current.network;
      const available=current.available_artifacts??[];
      const usable=current.network_available===true && available.length>0;
      network.options[1].disabled=!usable;
      const labels={confirm:'с подтверждением',auto:'автоматически',offline:'без сети',artifacts:'только выбранные зависимости'};
      notice(root.querySelector('[data-current]'), 'Сохранено: '+labels[current.approval]+' · '+labels[current.network]);
      notice(root.querySelector('[data-network]'),usable?'GoLoom загрузит только указанные файлы и проверит SHA-256. У команд нет прямого доступа в интернет.':'На сервере нет доступных зависимостей. Прямого доступа в интернет у команд нет.');
      for (const artifact of available) {
        const label=node('label',null,'git-confirm'), c=node('input');c.type='checkbox';c.name='artifact';c.value=artifact.id;c.checked=current.needs_reselection!==true && (current.artifacts??[]).includes(artifact.id);
        const description=node('span',artifact.filename||artifact.id);description.append(node('small',artifact.sha256,'muted permission-hash'));label.append(c,description);sources.append(label);
      }
      const show=()=>sources.hidden=network.value!=='artifacts'; network.onchange=show; show(); if(current.needs_reselection)notice(msg,'Список одобренных зависимостей изменился: запуски приостановлены. Проверьте имена и SHA-256, выберите файлы заново или включите «Без сети».','error');else if(saved)notice(msg,'Настройки чата сохранены.');
      let saving=false;
      form.onsubmit=async event=>{
        event.preventDefault(); if(saving||!live())return;
        const artifacts=network.value==='artifacts'?[...sources.querySelectorAll('input:checked')].map(e=>e.value):[];
        if(artifacts.length>4){notice(msg,'Можно выбрать не более четырёх зависимостей.','error');return;}
        if(network.value==='artifacts'&&(!usable||!artifacts.length)) {notice(msg,'Выберите доступную зависимость или режим «Без сети».','error');return;}
        const body={approval:approval.value,network:network.value,artifacts};
        if(body.approval==='auto'&&current.approval!=='auto'&&!window.confirm('Разрешить агенту выполнять команды в песочнице этого чата без дальнейших подтверждений?'))return;
        saving=true;const save=form.querySelector('button');save.disabled=true;
        try {await api(endpoint,{method:'PUT',body});if(live())await load(true);}
        catch(e){if(live())notice(msg,failure(e),'error');}finally{saving=false;save.disabled=false;}
      };
    } catch(e) {if(live())root.replaceChildren(node('p','Не удалось прочитать режимы. '+errorText(e),'feedback'),action('Повторить',()=>load()));}
  }
  return load();
}

export function mountGitWorkflow(root,chat,status,workflow,onChange) {
  const repo=status.repo, endpoint=routes(chat)+'/git/workflow';
  root.innerHTML=`<details class="git-workflow"><summary>Ветки, PR, Issues и права агента</summary>
    <p data-identity class="muted"></p><form class="settings-form workflow-grant"><label>Запись на GitHub для этого чата
      <select name="mode"><option value="off">Запрещена</option><option value="manual">По подтверждению</option><option value="auto">Автоматически в рабочих ветках</option></select></label>
      <small class="muted">Автоматически: создать рабочую ветку, отправить в неё коммит и открыть черновик PR. Отзыв и слияние PR подтверждаются отдельно. Чтобы отозвать доступ, выберите «Запрещена» и сохраните.</small>
      <label class="git-confirm"><input type="checkbox" name="autoIssues">Создавать Issues по моим заданиям без отдельного подтверждения в этом чате</label>
      <div><button type="submit" class="button">Сохранить доступ</button></div></form>
    <div data-commands></div><p class="feedback" role="status"></p><div data-results></div></details>`;
  const sel=s=>root.querySelector(s), form=sel('form'), commands=sel('[data-commands]'), results=sel('[data-results]'), msg=sel('.feedback'), details=sel('details');
  if(!workflow||workflow.repo!==repo) {details.replaceChildren(node('summary','Ветки и pull request'),node('p','Настройки доступа к этому репозиторию недоступны. Обновите состояние Git.','muted'));return;}
  const grant=workflow.mode, modes={off:'запрещена',manual:'по подтверждению',auto:'автоматически в рабочих ветках'};
  sel('[data-identity]').textContent=repo+' · '+workflow.branch+' · запись: '+(modes[grant]??'неизвестно');
  form.elements.mode.value=grant;for(const opt of form.elements.mode.options)if(opt.value!=='off'&&!workflow.has_key)opt.disabled=true;
  const issueOpt=form.elements.autoIssues;
  issueOpt.checked=workflow.auto_create_issues===true;
  const syncOpt=()=>{issueOpt.disabled=form.elements.mode.value!=='auto'||!workflow.has_key;if(issueOpt.disabled)issueOpt.checked=false;};
  form.elements.mode.onchange=syncOpt;syncOpt();
  const healthy=workflow.has_key&&workflow.enabled===true&&['manual','auto'].includes(grant)&&!workflow.pending;
  let busy=false;
  async function request(work,done) {
    if(busy||!root.isConnected)return;busy=true;root.setAttribute('aria-busy','true');notice(msg,'Запрос…');
    try{const response=await work();if(root.isConnected){notice(msg,'');await done(response);}}
    catch(e){if(root.isConnected)notice(msg,failure(e),'error');}
    finally{busy=false;root.removeAttribute('aria-busy');}
  }
  function op(body,done){return request(()=>api(endpoint,{method:'POST',body}),done);}
  function updateGrant(mode,ack=false){
    const words=mode==='off'?'Запретить дальнейшие операции записи':('Разрешить запись: '+modes[mode]);
    const autoIssues=mode==='auto'&&issueOpt.checked;
    if(!window.confirm(words+(autoIssues?' (в том числе публиковать Issues по вашим заданиям)':'')+' для '+repo+' только в этом чате?'+(ack?' Подтвердите, что результат предыдущей операции проверен на GitHub.':'')))return;
    void request(()=>api(endpoint,{method:'PUT',body:{repo,mode,auto_create_issues:autoIssues,confirm:true,...(ack?{ack_pending:true}:{})}}),()=>onChange('Доступ к репозиторию обновлён.'));
  }
  form.onsubmit=e=>{e.preventDefault();if(!busy&&(form.elements.mode.value!==grant || issueOpt.checked!==(workflow.auto_create_issues===true)))updateGrant(form.elements.mode.value);};
  if(!workflow.has_key)form.append(node('p','Для записи добавьте токен в настройках Git. Читать публичный репозиторий можно без токена.','muted'));
  if(workflow.pending){const p=node('p','Предыдущая операция не подтверждена сервером. Проверьте ветку, PR или Issue на GitHub; до проверки запись остановлена.','feedback');form.append(p,action('Результат проверен на GitHub',()=>updateGrant(form.elements.mode.value,true)));}
  function write(description,body,done){
    if(!healthy||busy||!window.confirm(description+'\nРепозиторий: '+repo+'\nHEAD: '+body.expected_head))return;
    void op({...body,confirm:true},done);
  }
  const browse=node('div',null,'file-actions');commands.append(browse);
  browse.append(action('Список веток',()=>list('branches',1)),action('Список PR',()=>list('prs',1)),action('Список Issues',()=>list('issues',1)));
  function list(what,page) {
    return op({action:what,page},r=>{
      results.replaceChildren(node('h4',({branches:'Ветки',prs:'Pull request',issues:'Открытые Issues'}[what])+' · стр. '+page));
      const items=r?.[what]??[];if(!items.length)results.append(node('p','На этой странице записей нет.','muted'));
      const ul=node('ul',null,'file-list');results.append(ul);
      for(const row of items){
        const li=node('li');ul.append(li);
        if(what==='branches'){
          li.append(node('span',row.name+(row.protected?' · защищена':'')),node('code',String(row.sha??'').slice(0,8)));
          if (healthy && row.sha && row.name!==workflow.branch && (row.name===workflow.base || (workflow.owned_branches??[]).includes(row.name))) {
            li.append(action('Переключиться',()=>write('Переключить чистую копию с '+workflow.branch+' на '+row.name+' @ '+row.sha+'?',{action:'switch_branch',branch:row.name,expected_head:workflow.sha,target_head:row.sha},()=>onChange('Рабочая ветка: '+row.name+'.'))));
          }
        }
        else if(what==='issues')li.append(action('#'+row.number+' · '+row.title,()=>op({action:'issue_view',number:row.number},r=>showIssue(r.issue))));
        else li.append(action('#'+row.number+' · '+row.title,()=>viewPR(row.number)),node('small',row.draft?'Черновик':row.state,'muted'));
      }
      const links=node('div',null,'file-actions');results.append(links);
      if(page>1)links.append(action('← Предыдущая',()=>list(what,page-1)));
      if((what==='issues'?r.may_have_more:items.length>=25)&&page<100)links.append(action('Следующая →',()=>list(what,page+1)));
    });
  }
  function formFor(parent,title,html,fn) {
    const group=node('details',null,'workflow-command');group.append(node('summary',title));
    const f=node('form',null,'settings-form');f.innerHTML=html;f.onsubmit=e=>{e.preventDefault();if(f.reportValidity())fn(f);};group.append(f);parent.append(group);return f;
  }
  if(healthy&&workflow.sha){
    const create=formFor(commands,'Создать рабочую ветку','<label>Суффикс ветки <input name="suffix" required maxlength="100" placeholder="fix-player"></label><small class="muted"></small><button class="button" type="submit">Создать и переключиться</button>',f=>{
      const branch=workflow.branch_prefix+f.elements.suffix.value.trim();
      write('Создать ветку '+branch+' из '+workflow.branch+' и переключить на неё рабочую копию?',{action:'create_branch',branch,expected_head:workflow.sha},()=>onChange('Создана ветка '+branch+'.'));
    });
    create.querySelector('small').textContent='Префикс этого чата: '+workflow.branch_prefix;
    if(workflow.feature_branch && workflow.branch!==workflow.base) formFor(commands,'Открыть черновик PR','<label>Заголовок <input name="title" required maxlength="180"></label><label>Описание <textarea name="body" rows="3" maxlength="4000"></textarea></label><button class="button" type="submit">Создать черновик PR</button>',f=>{
      const title=f.elements.title.value.trim();if(!title)return;
      write('Открыть черновик PR «'+title+'»: '+workflow.branch+' → '+workflow.base+'?',{action:'open_pr',title,body:f.elements.body.value,expected_head:workflow.sha},r=>{if(r.pr)showPR(r.pr);else onChange('Черновик PR создан.');});
    });
  }
  function showIssue(issue){
    if(!issue||!Number.isSafeInteger(issue.number)||issue.number<1)return;
    const link=node('a','#'+issue.number+' · '+issue.title);
    link.href='https://github.com/'+repo.split('/').map(encodeURIComponent).join('/')+'/issues/'+issue.number;link.target='_blank';link.rel='noopener noreferrer';
    results.replaceChildren(link,node('p',issue.state==='open'?'Открыто':'Закрыто','muted'));
    if(issue.body)results.append(node('pre',issue.body+(issue.truncated?'…':'')));
  }
  if(healthy&&workflow.sha){
    const draft=workflow.issue_draft, draftId=workflow.issue_draft_id||'';
    const f=formFor(commands,draft?'Проверить черновик Issue от агента':'Создать Issue','<label>Заголовок Issue <input name="issueTitle" required maxlength="240"></label><label>Описание <textarea name="issueBody" rows="4" maxlength="6000"></textarea></label><small class="muted">Для публикации у токена должно быть разрешение Issues: write.</small><button class="button" type="submit">Опубликовать Issue</button>',()=>{
      const title=f.elements.issueTitle.value.trim(),body=f.elements.issueBody.value;
      if(!title)return;
      write('Опубликовать на GitHub Issue «'+title+'»?\n'+body,{action:'create_issue',title,body,expected_head:workflow.sha,...(draftId?{preview_id:draftId}:{})},r=>{if(r?.issue?.url){f.elements.issueTitle.value='';f.elements.issueBody.value='';if(draft)return onChange('Issue #'+r.issue.number+' опубликовано: '+r.issue.url);showIssue(r.issue);}});
    });
    if(draft){f.closest('details').open=true; f.elements.issueTitle.value=draft.title;f.elements.issueBody.value=draft.body;
      f.append(action('Отклонить черновик',()=>{if(!busy&&window.confirm('Удалить локальный черновик Issue «'+draft.title+'»? На GitHub ничего не изменится.'))op({action:'discard_issue_draft',preview_id:draftId,confirm:true},()=>onChange('Черновик удалён.'));}));}
  }
  function viewPR(number){return op({action:'pr_view',number},r=>showPR(r.pr));}
  function showPR(pr){
    results.replaceChildren();if(!pr||!Number.isSafeInteger(pr.number)||pr.number<1)return;
    const link=node('a','#'+pr.number+' · '+pr.title);link.href='https://github.com/'+repo.split('/').map(encodeURIComponent).join('/')+'/pull/'+pr.number;link.target='_blank';link.rel='noopener noreferrer';
    results.append(link,node('p',pr.head+' → '+pr.base+' · '+(pr.draft?'черновик':pr.state),'muted'),node('p','Проверяемый коммит: '+pr.sha,'muted git-head'));
    if(!healthy||pr.state!=='open'||!pr.sha||pr.base!==workflow.base||pr.can_manage!==true)return;
    formFor(results,'Отправить отзыв','<label>Решение <select name="event"><option value="COMMENT">Комментарий</option><option value="APPROVE">Одобрить</option><option value="REQUEST_CHANGES">Запросить изменения</option></select></label><label>Текст <textarea name="body" required rows="2" maxlength="4000"></textarea></label><button class="button" type="submit">Отправить отзыв</button>',f=>{
      const value=f.elements.event.value, body=f.elements.body.value.trim();if(!body)return;
      write('Отправить отзыв «'+f.elements.event.selectedOptions[0].textContent+'» в PR #'+pr.number+'?',{action:'review_pr',number:pr.number,event:value,body,expected_head:pr.sha},()=>notice(msg,'Отзыв отправлен.'));
    });
    if(pr.draft)results.append(action('Передать на ревью',()=>write('Пометить черновик PR #'+pr.number+' как готовый к ревью?',{action:'ready_pr',number:pr.number,expected_head:pr.sha},r=>r?.pr?showPR(r.pr):onChange('PR передан на ревью.'))));
    if(!pr.draft)results.append(action('Слить PR #'+pr.number,()=>write('Слить PR #'+pr.number+' «'+pr.title+'» из '+pr.head+' в '+pr.base+'?',{action:'merge_pr',number:pr.number,expected_head:pr.sha},()=>onChange('PR #'+pr.number+' слит.'))));
  }
}
