import {api} from './api.js';
import {errorText as errors, providerError} from './errors.js';
import {mountAdmin, roleText} from './admin.js';
import {mountSkills} from './skills.js';
import {mountSandboxPreferences,mountGitWorkflow} from './chat-permissions.js';
import {markdownRenderer} from './markdown.js';
import 'katex/dist/katex.min.css';
import './style.css';

const md = markdownRenderer(window);
const app = document.querySelector('#app');
const state = { version:null, user:null, chats:[], providers:[], active:null, busy:null, uploading:null, approvals:new Map(), epoch:0, view:0, loaded:true, drafts:new Map() };
const pendingFiles = new Map(), runState = new Map(), observers = new Map(), catalog = new Map(), starting = new Set();
const runStatus = {starting:'Запуск',running:'В работе',done:'Готово',failed:'Ошибка',cancelled:'Остановлено'};
const pulseResets = new Set();
const currentBusy = () => pulseResets.has(state.active) || starting.has(state.active) || runState.get(state.active)?.status==='running';
const activeFiles = id => pendingFiles.get(id) ?? [];
function renderPending(){
  const box=q('#composer-files');box.replaceChildren();
  for(const file of activeFiles(state.active)){
    const chip=element('span','queued-file');chip.append(downloadLink(state.active,file,'file-chip'));
    const remove=button('×',()=>{pendingFiles.set(state.active,activeFiles(state.active).filter(x=>x.name!==file.name));renderPending();},'remove-file');
    remove.setAttribute('aria-label','Открепить '+file.name);chip.append(remove);box.append(chip);
  }
  box.hidden=!box.childElementCount;
}
const chatPath = id => '/chats/' + encodeURIComponent(id);
const defer = fn => Promise.resolve().then(fn);
const icon = (name, width=20) => {
  const paths = {
    plus:'<path d="M12 5v14M5 12h14"/>',
    chat:'<path d="M20 11.5a7.5 7.5 0 0 1-7.5 7.5H5l1.5-3.5a7.5 7.5 0 1 1 13.5-4Z"/>',
    attach:'<path d="m8 13 5.5-5.5a2 2 0 1 1 2.8 2.8l-7 7a3.5 3.5 0 1 1-5-5l7-7a5 5 0 0 1 7 7l-6.5 6.5"/>',
    up:'<path d="m6 11 6-6 6 6m-6-6v14"/>',
    stop:'<rect x="7" y="7" width="10" height="10" rx="1"/>',
    menu:'<path d="M4 6h16M4 12h16M4 18h16"/>',
    settings:'<circle cx="12" cy="12" r="3"/><path d="m10 3-.8 2.6-2 1.2-2.7-.5L3 9l2 1.9v2.2L3 15l1.5 2.7 2.7-.5 2 1.2.8 2.6h4l.8-2.6 2-1.2 2.7.5L21 15l-2-1.9v-2.2L21 9l-1.5-2.7-2.7.5-2-1.2L14 3Z"/>',
    trash:'<path d="M4 7h16M9 7V4h6v3m3 0-1 13H7L6 7m4 4v5m4-5v5"/>',
    close:'<path d="m6 6 12 12M6 18 18 6"/>',
    download:'<path d="M12 3v12m-5-5 5 5 5-5M4 17v4h16v-4"/>',
    logo:'<path d="m4 8 8-4 8 4-8 4zM4 12l8 4 8-4M4 16l8 4 8-4"/>',
  };
  return `<svg aria-hidden="true" width="${width}" height="${width}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">${paths[name] ?? ''}</svg>`;
};
const brand = `<div class="brand"><div class="brand-mark">${icon('logo',22)}</div><span>GoLoom<small>РАБОЧЕЕ ПРОСТРАНСТВО</small></span></div>`;
const q = (selector, root=app) => root.querySelector(selector);
const element = (tag, cls, text) => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
};
const feedback = (node, text='', kind='') => {
  node.textContent = text;
  node.dataset.kind = kind;
};
const button = (label, fn, cls='button') => {
  const b = element('button', cls, label);
  b.type = 'button';
  b.addEventListener('click', fn);
  return b;
};
const lock = (submitter, fn) => {
  if (submitter) submitter.disabled = true;
  return defer(fn).finally(() => {
    if (submitter?.isConnected) submitter.disabled = false;
  });
};

function loginPage(mode='login', note='', invite='') {
  const register = mode === 'register';
  app.innerHTML = `<main class="auth">
    <section class="auth-story">${brand}<div><p class="eyebrow">01 / ВАША РАБОЧАЯ СРЕДА С ИИ</p><h1>Место для идей и работы</h1><p>Подключайте свои модели, работайте с файлами и сохраняйте переписку в одном месте.</p></div><div class="auth-footer"><i></i> ЧАТЫ · МОДЕЛИ · ФАЙЛЫ</div></section>
    <section class="auth-panel"><div class="auth-form"><div class="mobile-brand">${brand}</div><h2>${register ? 'Создать аккаунт' : 'Вход в GoLoom'}</h2><p>${register ? 'Настройте своё рабочее пространство.' : 'Войдите, чтобы продолжить работу.'}</p>
      <form><label>Электронная почта<input type="email" name="email" autocomplete="email" required maxlength="254"></label>
      <label>Пароль<input type="password" name="password" autocomplete="${register ? 'new-password' : 'current-password'}" required ${register ? 'minlength="12" maxlength="72"' : ''}></label>
      ${register ? '<label>Код приглашения<input name="invite_code" autocomplete="off" spellcheck="false" maxlength="180" placeholder="Если вам прислали код"></label>' : ''}
      <button class="button primary" type="submit">${register ? 'Создать аккаунт' : 'Войти'}</button>
      <p class="feedback" aria-live="polite"></p></form>
      <div class="switch-auth">${register ? 'Уже есть аккаунт?' : 'Впервые здесь?'} <button class="link-button" id="auth-switch">${register ? 'Войти' : 'Зарегистрироваться'}</button></div>
    </div></section></main>`;
  const form = q('form');
  if (register && form.elements.invite_code) form.elements.invite_code.value = invite;
  const submitVersion = element('p','muted version-label');
  submitVersion.textContent = versionLabel(state.version);
  q('.auth-form').append(submitVersion);
  feedback(q('.feedback',form), note, note ? 'error' : '');
  q('#auth-switch').onclick = () => loginPage(register ? 'login' : 'register');
  form.onsubmit = event => {
    event.preventDefault();
    feedback(q('.feedback',form));
    const {email,password,invite_code} = Object.fromEntries(new FormData(form));
    const body = {email,password};
    if (register && invite_code?.trim()) body.invite_code = invite_code.trim();
    lock(event.submitter, async () => {
      try {
        const user = await api('/auth/' + mode,{method:'POST',body});
        form.elements.password.value = '';
        await start(user);
      } catch (e) {
        form.elements.password.value = '';
        feedback(q('.feedback',form), errors(e), 'error');
      }
    });
  };
}

function shell() {
  app.innerHTML = `<div class="layout">
    <aside class="rail" id="rail" aria-label="Чаты">
      <div class="rail-top">${brand}<button type="button" class="button new-chat" id="new">${icon('plus',18)} Новый чат</button></div>
      <div class="rail-list"><p class="eyebrow">ЧАТЫ</p><nav id="chats"></nav></div>
      <div class="rail-footer"><div class="person"><span class="avatar" id="avatar"></span><div class="person-meta"><span id="email"></span><small class="version-label muted"></small></div></div>
        <button type="button" class="icon-button" id="settings" title="Настройки" aria-label="Настройки">${icon('settings')}</button>
      </div>
    </aside>
    <button class="backdrop" id="backdrop" aria-hidden="true" tabindex="-1"></button>
    <main class="workspace">
      <header class="topbar"><button type="button" class="icon-button menu-button" id="menu" aria-label="Показать чаты" aria-expanded="false">${icon('menu')}</button>
        <nav class="section-nav" aria-label="Разделы GoLoom">
          <button type="button" class="tab" data-section="chat" aria-current="page">Чат</button>
          <button type="button" class="tab" data-section="settings">Настройки</button>
          ${isAdmin() ? '<button type="button" class="tab" data-section="admin">Админка</button>' : ''}
        </nav>
        <div class="chat-title" id="title"></div>
        <button type="button" class="button quiet files-button" id="files">${icon('attach',17)} <span>Файлы и инструменты</span></button>
      </header>
      <div id="file-strip" class="file-strip" aria-label="Файлы чата для скачивания" hidden></div>
      <section id="feed" aria-label="Переписка" tabindex="0"></section>
      <section class="composer-area">
        <p id="error" class="feedback" aria-live="polite"></p>
        <div class="tool-status" id="status" role="status"></div>
        <div id="approval-overlay"></div>
        <form class="composer">
          <div class="drop-hint" hidden>Отпустите файл, чтобы прикрепить к чату</div>
          <div id="composer-files" class="composer-files" aria-label="Прикреплённые файлы" hidden></div>
          <input type="file" id="attachment-input" multiple hidden>
          <label class="sr-only" for="prompt">Сообщение</label><textarea id="prompt" name="message" rows="2" placeholder="Чем помочь?"></textarea>
          <div id="pulse-row" hidden>
            <div class="pulse-controls">
              <label for="pulse-provider">Субагенты</label>
              <select id="pulse-provider"></select>
              <input id="pulse-model" list="pulse-models" aria-label="Модель субагентов Pulse Relay" maxlength="200" autocomplete="off" hidden>
            </div>
            <small class="muted" id="pulse-hint" hidden>Модель может передавать задания и данные из чата выбранному Pulse Relay.</small>
          </div>
          <datalist id="pulse-models"></datalist><datalist id="provider-models"></datalist>
          <div class="composer-bar">
            <button type="button" class="icon-button" id="attach" title="Прикрепить файл" aria-label="Прикрепить файл">${icon('attach',18)}</button>
            <label class="sr-only" for="provider">Провайдер</label><select id="provider" class="provider" aria-label="Провайдер"></select>
            <label class="sr-only" for="model">Идентификатор модели</label><input id="model" class="model" name="model" placeholder="Модель по умолчанию" autocomplete="off" maxlength="200">
            <button type="submit" class="send" id="send" aria-label="Отправить сообщение" title="Отправить сообщение">${icon('up')}</button>
            <button type="button" class="send" id="stop" aria-label="Остановить ответ" title="Остановить ответ" hidden>${icon('stop')}</button>
          </div>
        </form>
        <button type="button" class="link-button" id="pulse-reset" hidden>Сбросить сессию Pulse</button>
        <p class="composer-hint">Enter — отправить · Shift + Enter — новая строка</p>
      </section>
      <section id="section-page" aria-label="Раздел" hidden></section>
    </main>
    <dialog id="dialog" aria-labelledby="dialog-title">
      <div class="dialog-header"><h2 id="dialog-title"></h2><button class="icon-button" id="dialog-close" type="button" aria-label="Закрыть окно">${icon('close')}</button></div>
      <div id="dialog-body"></div>
    </dialog>
  </div>`;
  q('#email').textContent = state.user.email;
  q('#avatar').textContent = state.user.email.slice(0,1).toUpperCase();
  q('#menu').onclick = () => drawer(q('.layout').dataset.drawer !== 'true');
  q('#backdrop').onclick = () => drawer(false);
  q('#rail').onkeydown = event => { if (event.key === 'Escape') {drawer(false); q('#menu').focus();} };
  q('#new').onclick = createChat;
  q('#settings').onclick = settings;
  for (const nav of app.querySelectorAll('.section-nav [data-section]')) {
    nav.onclick = () => nav.dataset.section === 'settings' ? settings() : nav.dataset.section === 'admin' ? adminPage() : navigateChat();
  }
  updateVersion();
  q('#files').onclick = files;
  q('#dialog-close').onclick = () => q('#dialog').close();
  q('#dialog').onclose = () => q('#dialog-body').replaceChildren();
  const composer = q('.composer'), attachInput = q('#attachment-input');
  composer.onsubmit = send;
  q('#attach').onclick = () => attachInput.click();
  attachInput.onchange = () => {
    const selected = Array.from(attachInput.files ?? []);
    attachInput.value = '';
    if (selected.length) attachFiles(selected);
  };
  composer.onpaste = event => {
    const attachments = Array.from(event.clipboardData?.files ?? []);
    if (attachments.length) {
      if (!event.clipboardData.getData('text/plain')) event.preventDefault();
      attachFiles(attachments,{rename:true});
    }
  };
  const drag = event => Array.from(event.dataTransfer?.types ?? []).includes('Files');
  const workspace = q('.workspace');
  workspace.ondragover = event => {
    if (!drag(event) || workspace.dataset.section !== 'chat') return;
    event.preventDefault();
    event.dataTransfer.dropEffect = state.uploading || currentBusy() ? 'none' : 'copy';
    q('.drop-hint').hidden = false;
  };
  workspace.ondragleave = event => {
    if (!workspace.contains(event.relatedTarget)) q('.drop-hint').hidden = true;
  };
  workspace.ondrop = event => {
    if (!drag(event) || workspace.dataset.section !== 'chat') return;
    event.preventDefault();
    q('.drop-hint').hidden = true;
    const attachments = Array.from(event.dataTransfer?.files ?? []);
    if (attachments.length) attachFiles(attachments);
  };
  q('#stop').onclick = async () => { const id=state.active, r=runState.get(id); if(!r || r.status!=='running')return; try{await api(chatPath(id)+'/runs/'+encodeURIComponent(r.id),{method:'DELETE'});}catch(e){if(state.active===id)showError(errors(e));}};
  q('#pulse-reset').onclick=async()=>{
    const id=state.active,epoch=state.epoch;
    if(!id || currentBusy() || !confirm('Начать новую сессию Pulse в этом чате? Переписка, файлы и выбранная модель сохранятся.'))return;
    pulseResets.add(id);syncSend();
    try{
      await api(chatPath(id)+'/pulse/reset',{method:'POST',body:{confirm:true}});
      if(state.active===id && state.epoch===epoch)feedback(q('#status'),'Сессия Pulse сброшена. Следующее сообщение начнёт новую сессию Pulse.');
    }catch(e){if(state.active===id && state.epoch===epoch)showError(e.status===409?'В чате выполняется задача. Дождитесь завершения и повторите.':errors(e));}
    finally{if(state.epoch===epoch){pulseResets.delete(id);syncSend();}}
  };
  q('#prompt').onkeydown = e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      if (!currentBusy()) q('.composer').requestSubmit();
    }
  };
  q('#prompt').oninput = e => state.drafts.set(state.active ?? '', e.target.value);
  for (const id of ['#model','#pulse-model']) {
    q(id).oninput = () => rememberPreferences(true);
    q(id).onchange = () => rememberPreferences(false);
    q(id).onblur = () => flushPreferences(state.active);
  }
  q('#provider').onchange = () => { providerDefaults(); rememberPreferences(false); };
  q('#pulse-provider').onchange = () => { pulseDefaults(); rememberPreferences(false); syncSend(); };
  pulseModels();
}

function isAdmin() { return state.user?.role === 'owner' || state.user?.role === 'admin'; }
function versionLabel(version) {
  if (!version) return '';
  const label = typeof version.version === 'string' ? version.version.trim() : '';
  const commit = typeof version.commit === 'string' && version.commit !== 'unknown' ? version.commit.trim().slice(0,10) : '';
  return [label,commit && !label.includes(commit) ? commit : ''].filter(Boolean).join(' · ');
}
function updateVersion() {
  for (const node of app.querySelectorAll('.version-label')) node.textContent = versionLabel(state.version);
}
function syncURL(path,mode='push') {
  if (mode && location.pathname !== path) history[mode+'State'](null,'',path);
}
function chatURL(id) { return id==null ? '/' : '/chat/'+encodeURIComponent(id); }
function navigateChat() {
  setSection('chat');
  syncURL(chatURL(state.active));
}
async function route() {
  if (!state.user || !q('.workspace')) return;
  const path = location.pathname;
  if (path === '/settings') {settings({mode:null}); return;}
  if (path === '/admin' && isAdmin()) {adminPage({mode:null}); return;}
  const entry = path.match(/^\/chat\/([^/]+)$/);
  if (entry) {
    try { await openChat(decodeURIComponent(entry[1]),{mode:null}); return; } catch { /* malformed URL */ }
  }
  createChat({mode:path==='/' ? null : 'replace',focus:false,clear:false});
}
window.addEventListener('popstate',()=>{route();});
// Stop observers, never server jobs, when the page is frozen or closed.
window.addEventListener('pagehide',()=>observers.clear());
window.addEventListener('pageshow',e=>{if(e.persisted && state.user)route();});
function setSection(section) {
  if (section === 'admin' && !isAdmin()) section = 'chat';
  const page = q('#section-page');
  const workspace = q('.workspace');
  if (workspace.dataset.section !== section) page.replaceChildren();
  workspace.dataset.section = section;
  page.hidden = section === 'chat';
  q('#title').hidden = section !== 'chat';
  q('#files').hidden = section !== 'chat';
  for (const nav of app.querySelectorAll('.section-nav [data-section]')) {
    if (nav.dataset.section === section) nav.setAttribute('aria-current','page');
    else nav.removeAttribute('aria-current');
  }
  drawer(false);
  return page;
}
function adminPage({mode='push'}={}) {
  if (!isAdmin()) return;
  syncURL('/admin',mode);
  const page = setSection('admin');
  mountAdmin(page,{role:state.user.role, userId:state.user.id});
}
function drawer(open) {
  q('.layout').dataset.drawer = String(open);
  q('#menu').setAttribute('aria-expanded', String(open));
  q('#menu').setAttribute('aria-label', open ? 'Скрыть чаты' : 'Показать чаты');
}
function modal(title) {
  const d = q('#dialog');
  q('#dialog-title').textContent = title;
  const body = q('#dialog-body');
  body.replaceChildren();
  if (!d.open) d.showModal();
  return body;
}

async function start(user) {
  state.user = user;
  state.chats = []; state.providers = []; state.active = null; state.loaded = true; state.view=0;
  state.uploading=null; state.approvals.clear();
  state.drafts.clear(); clearPreferences(); pulseResets.clear(); pendingFiles.clear(); runState.clear(); observers.clear(); starting.clear(); catalog.clear();
  const epoch = ++state.epoch;
  shell();
  renderChats(); renderProviders(); resetFeed();
  const initialPath=location.pathname;
  const [chats, providers] = await Promise.allSettled([api('/chats'),api('/providers')]);
  if (epoch !== state.epoch) return;
  if ([chats,providers].some(r => r.status === 'rejected' && r.reason?.status === 401)) {
    endSession('Войдите снова.');
    return;
  }
  if (chats.status === 'fulfilled') state.chats = chats.value ?? [];
  if (providers.status === 'fulfilled') state.providers = providers.value ?? [];
  for(const c of state.chats) if(c.last_run)runState.set(c.id,c.last_run);
  for(const [id,r] of Array.from(runState).filter(([,r])=>r.status==='running').slice(0,6)) observe(id,r,null);
  renderChats(); renderProviders();
  const problem = [chats,providers].find(r=>r.status === 'rejected');
  if (location.pathname===initialPath && state.view===0) await route();
  if (problem) showError(errors(problem.reason));
}

function showError(message) { const e = q('#error'); if (e) feedback(e,message,'error'); }
function renderChats() {
  const container = q('#chats');
  container.replaceChildren();
  for (const chat of state.chats) {
    const b = button(chat.title || 'Без названия', () => openChat(chat.id), 'chat-button');
    const glyph = element('span','chat-glyph');
    glyph.innerHTML = icon('chat',16);
    b.prepend(glyph);
    const run=runState.get(chat.id);
    if(run){const badge=element('small','run-badge',runStatus[run.status]||'Задача');badge.dataset.status=run.status;badge.title=[run.model,run.id].filter(Boolean).join(' · ');b.append(badge);}
    if (chat.id === state.active) b.setAttribute('aria-current','page');
    const row=element('div','chat-row');
    const remove=button('',()=>removeChat(chat,remove),'icon-button chat-delete');
    remove.setAttribute('aria-label','Удалить чат: '+(chat.title || 'Без названия'));
    remove.title='Удалить чат'; remove.innerHTML=icon('trash',15);
    row.append(b,remove); container.append(row);
  }
  if (!state.chats.length) container.append(element('p','rail-empty','Чатов пока нет.'));
}
const pulseKind = 'pulse_relay';
const defaultPulseModel = 'gpt-6.2-astra-ultra';

function pulseModels(ids=[]) {
  const list=q('#pulse-models');
  const models=new Set([defaultPulseModel,'gpt-6.2-astra-high','gpt-6.2-sol-high','gpt-6.1-terra-ultra',...ids]);
  list.replaceChildren(...Array.from(models,id=>new Option(id,id)));
}
function pulseDefaults() {
  const p=state.providers.find(v=>v.kind===pulseKind && String(v.id)===q('#pulse-provider').value);
  const model=q('#pulse-model');
  model.hidden=q('#pulse-hint').hidden=!p;
  model.value=p?.model || '';
  model.placeholder=p?.model || defaultPulseModel;
}
function resetPulse() {
  q('#pulse-provider').value='';
  pulseDefaults();
}
function renderPulseEvent(output,data) {
  const row=output.parentElement;
  let panel=q('.pulse-progress',row);
  if (!panel) {
    panel=element('div','pulse-progress');
    panel.setAttribute('role','status');
    row.insertBefore(panel,output);
  }
  let item=Array.from(panel.children).find(v=>v.dataset.call===data.id);
  if (!item) {
    item=element('span');
    item.dataset.call=data.id;
    panel.append(item);
  }
  item.dataset.state=data.state;
  const label={running:'в работе',done:'готово',failed:'ошибка'}[data.state] || 'ожидание';
  item.textContent=data.agent+' · '+data.model+' · '+label;
  if (data.state==='failed' && data.error) item.textContent+=' · '+providerError(data);
}
// The draft at / is local. Saved chats get their choices in the initial chat list,
// so navigating never waits for a preferences request or reuses another chat's DOM.
let draftPreferences=null;
const preferenceWrites=new Map();
function clearPreferences() {
  draftPreferences=null;
  for(const entry of preferenceWrites.values()) clearTimeout(entry.timer);
  preferenceWrites.clear();
}
function currentPreferences() {
  const pid=q('#provider').value;
  if(!pid)return null;
  const p={provider_id:pid};
  const m=q('#model').value.trim();
  if(!q('#model').readOnly && m)p.model=m;
  if(!q('#pulse-row').hidden && q('#pulse-provider').value){
    p.pulse_provider_id=q('#pulse-provider').value;
    if(q('#pulse-model').value.trim())p.pulse_model=q('#pulse-model').value.trim();
  }
  return p;
}
function rememberPreferences(debounce) {
  const prefs=currentPreferences(), id=state.active;
  if(!id){draftPreferences=prefs;return;}
  if(!prefs)return;
  const chat=state.chats.find(c=>c.id===id);
  if(!chat)return;
  chat.preferences=prefs;
  const entry=preferenceWrites.get(id)??{epoch:state.epoch};
  preferenceWrites.set(id,entry);entry.pending=prefs;
  clearTimeout(entry.timer);
  if(debounce)entry.timer=setTimeout(()=>flushPreferences(id),350);
  else flushPreferences(id);
}
async function flushPreferences(id) {
  const entry=preferenceWrites.get(id);
  if(!entry||entry.saving||!entry.pending)return;
  clearTimeout(entry.timer);entry.saving=true;
  try {
    while(entry.pending && entry.epoch===state.epoch && preferenceWrites.get(id)===entry){
      const prefs=entry.pending;entry.pending=null;
      try{await api(chatPath(id)+'/preferences',{method:'PUT',body:prefs,keepalive:true});}
      catch(e){
        if(!entry.pending){
          entry.pending=prefs; // Retry on a subsequent edit, send or departure, not in a retry loop.
          if(state.active===id && entry.epoch===state.epoch)showError('Модель чата не сохранена: '+errors(e));
          break;
        }
      }
    }
  }finally{entry.saving=false;if(!entry.pending && preferenceWrites.get(id)===entry)preferenceWrites.delete(id);}
}
window.addEventListener('pagehide',()=>{for(const id of preferenceWrites.keys())flushPreferences(id);});
function restorePreferences() {
  const p=state.active==null?draftPreferences:state.chats.find(c=>c.id===state.active)?.preferences;
  const list=q('#provider');
  // Do not silently substitute another billed provider when access was revoked.
  let unavailable=list.querySelector('[data-unavailable]');
  if(unavailable)unavailable.remove();
  if(p?.provider_id && !state.providers.some(v=>String(v.id)===p.provider_id)){
    unavailable=new Option('Провайдер недоступен. Выберите другой','');unavailable.disabled=true;unavailable.dataset.unavailable='1';list.add(unavailable);list.value='';
  }else if(p?.provider_id)list.value=p.provider_id;
  else list.selectedIndex=0;
  providerDefaults(p);
}
function providerDefaults(prefs=null) {
  const selected = q('#provider').value;
  const p = state.providers.find(provider => String(provider.id) === selected);
  const model = q('#model');
  model.value = p?.shared ? (p.model ?? '') : prefs?.model ?? p?.model ?? '';
  model.readOnly = Boolean(p?.shared);
  model.title = p?.shared ? 'Модель задана владельцем провайдера' : '';
  model.placeholder = p?.model || 'Модель по умолчанию';
  if(p&&!p.shared){
    model.setAttribute('list','provider-models');
    const fill=()=>{if(q('#provider')?.value!==selected)return;const items=[p.model,...(catalog.get(selected)??[]),...(p.kind===pulseKind?Array.from(q('#pulse-models').options,x=>x.value):[])];
      q('#provider-models').replaceChildren(...Array.from(new Set(items.filter(Boolean)),x=>new Option(x,x)));};fill();
    const epoch=state.epoch;
    if(!catalog.has(selected))api('/providers/'+encodeURIComponent(selected)+'/models').then(x=>{if(state.epoch===epoch){catalog.set(selected,x?.models??[]);fill();}}).catch(()=>{});
  }else model.removeAttribute('list');
  const workers=q('#pulse-provider');
  workers.replaceChildren(new Option('Отключены',''));
  for (const relay of state.providers.filter(v=>v.kind===pulseKind && !v.shared)) {
    workers.add(new Option(relay.name,String(relay.id)));
  }
  q('#pulse-row').hidden=p?.kind===pulseKind || workers.options.length===1;
  resetPulse();
  if(!q('#pulse-row').hidden && prefs?.pulse_provider_id && [...workers.options].some(o=>o.value===prefs.pulse_provider_id)){
    workers.value=prefs.pulse_provider_id;pulseDefaults();
    if(prefs.pulse_model)q('#pulse-model').value=prefs.pulse_model;
  }
  syncSend();
}
function renderProviders() {
  const list = q('#provider');
  list.replaceChildren();
  for (const provider of state.providers) list.add(new Option(provider.name+(provider.shared ? ' · Общий' : ''),String(provider.id)));
  if (!list.options.length) {
    list.add(new Option('Нет провайдера',''));
  }
  list.disabled = !state.providers.length;
  restorePreferences();
}

function resetFeed() {
  const feed = q('#feed');
  feed.replaceChildren();
  const chat = state.chats.find(x => x.id === state.active);
  q('#title').textContent = chat?.title || 'GoLoom';
  q('#files').disabled = !chat;
  q('#file-strip').replaceChildren();
  q('#file-strip').hidden = true;
  renderPending();
  renderApprovals();
  q('#prompt').value = state.drafts.get(state.active ?? '') ?? '';
  if (!chat) {
    const landing = element('div','landing');
    landing.innerHTML = `<span class="landing-mark">${icon('logo',30)}</span><p class="eyebrow">ВАШЕ РАБОЧЕЕ ПРОСТРАНСТВО</p><h1>С чего начнём?</h1><p>Начните чат, выберите модель и при необходимости добавьте файл.</p>`;
    if (!state.providers.length) landing.append(button('Подключить провайдера', settings,'button'));
    feed.append(landing);
  }
}
function emptyChat() {
  const feed = q('#feed');
  if (feed.childElementCount) return;
  const start = element('div','landing');
  start.append(element('span','landing-mark'),element('h1',null,'Начните переписку'),element('p',null,'Напишите сообщение или прикрепите файл скрепкой.'));
  start.firstChild.innerHTML = icon('chat',24);
  feed.append(start);
}
function scrollFeed(force=false) {
  const feed = q('#feed');
  if (force || feed.scrollHeight - feed.scrollTop - feed.clientHeight < 120) feed.scrollTop = feed.scrollHeight;
}
function message(role, content, parent=q('#feed'), files=[], id=state.active) {
  q('.landing',parent)?.remove();
  const row = element('article', 'message ' + (role === 'assistant' ? 'assistant' : role === 'user' ? 'user' : 'tool'));
  const title = role === 'assistant' ? 'Ассистент' : role === 'user' ? 'Вы' : 'Инструмент';
  row.append(element('p','message-label',title));
  const body = element('div','message-body');
  if (role === 'assistant') body.innerHTML = md(content);
  else body.textContent = content;
  row.append(body);
  showMessageFiles(row,id,files);
  parent.append(row);
  return body;
}
async function openChat(id, {navigate=true,mode='push'}={}) {
  const epoch = state.epoch;
  const view = ++state.view;
  if (navigate) {setSection('chat'); syncURL(chatURL(id),mode);}
  flushPreferences(state.active);
  state.active = id;
  restorePreferences();
  state.loaded = false;
  drawer(false);
  showError('');
  feedback(q('#status'));
  resetFeed(); renderChats(); syncSend();
  const feed = q('#feed');
  refreshFileStrip(id);
  const loading = element('p','loading','Загружаем переписку…');
  feed.append(loading);
  try {
    const [latest,messages] = await Promise.all([api(chatPath(id)+'/runs/latest').catch(()=>undefined),api(chatPath(id)+'/messages')]);
    if (epoch !== state.epoch || view !== state.view) return;
    loading.remove();
    for (const entry of messages ?? []) message(entry.role,entry.content,feed,entry.files,id);
    if(latest){runState.set(id,latest);renderChats();
      if(latest.status==='running'){const output=message('assistant','');observe(id,latest,output);}
      else runJournal(id,latest,feed);
    }
    emptyChat(); scrollFeed(true);
  } catch (e) {
    if (epoch !== state.epoch || view !== state.view) return;
    if (e.status===404 && navigate) {
      state.chats=state.chats.filter(chat=>chat.id!==id);
      createChat({mode:'replace',focus:false,clear:false});
      showError('Этот чат не найден или уже удалён.');
    } else {loading.remove(); showError(errors(e)); emptyChat();}
  } finally {
    if (epoch === state.epoch && view === state.view) {state.loaded = true; syncSend();}
  }
}
function createChat({mode='push',focus=true,clear=true}={}) {
  if (!state.user) return;
  if (state.uploading && focus) return;
  flushPreferences(state.active);
  if (clear) {state.drafts.delete(''); draftPreferences=null;}
  ++state.view; state.active=null; state.loaded=true;
  restorePreferences();
  setSection('chat'); syncURL('/',mode);
  feedback(q('#status')); showError('');
  resetFeed(); renderChats(); syncSend();
  if (focus) q('#prompt').focus();
}
async function persistChat(title,{epoch,view,signal}={}) {
  const prefs=currentPreferences();
  const chat=await api('/chats',{method:'POST',signal,body:{title,...(prefs&&{preferences:prefs})}});
  if (epoch!==state.epoch) return null;
  state.chats.unshift(chat);
  if (view===state.view && state.active==null) {
    state.active=chat.id; ++state.view;
    if(draftPreferences && JSON.stringify(draftPreferences)!==JSON.stringify(prefs))rememberPreferences(false);
    draftPreferences=null;
    if (state.drafts.has('')) state.drafts.set(chat.id,state.drafts.get(''));
    state.drafts.delete('');
    resetFeed(); refreshFileStrip(chat.id);
    if (q('.workspace').dataset.section==='chat') syncURL(chatURL(chat.id),'replace');
  }
  renderChats();
  return chat.id;
}
async function removeChat(chat,button) {
  if (!confirm('Удалить чат «'+(chat.title || 'Без названия')+'», переписку и файлы?')) return;
  const epoch=state.epoch;
  await lock(button,async()=>{
    try {
      await api(chatPath(chat.id),{method:'DELETE'});
      if (epoch!==state.epoch) return;
      state.chats=state.chats.filter(x=>x.id!==chat.id);
      state.drafts.delete(chat.id);
      const writes=preferenceWrites.get(chat.id);if(writes)clearTimeout(writes.timer);preferenceWrites.delete(chat.id);
      if (state.active===chat.id) createChat({mode:'replace',focus:false,clear:false});
      else renderChats();
    } catch (e) {if (epoch===state.epoch) showError(errors(e));}
  });
}
async function attachFiles(files,{rename=false}={}) {
  if (!state.user || !state.loaded || currentBusy() || state.uploading) {
    showError('Дождитесь завершения текущего действия.');
    return;
  }
  const picked=Array.from(files).slice(0,12);
  const allowed=picked.filter(f=>f.size<=20*1024*1024);
  if (!allowed.length) {showError('Файл превышает лимит 20 МБ.');return;}
  const epoch=state.epoch, view=state.view;
  const job={}; state.uploading=job; syncSend(); showError('');
  let id=state.active;
  const problems=[];
  if (files.length>picked.length) problems.push('За один раз можно прикрепить до 12 файлов.');
  if (picked.length>allowed.length) problems.push('Файлы больше 20 МБ пропущены.');
  try {
    if (id==null) id=await persistChat(Array.from('Файл: '+allowed[0].name).slice(0,40).join(''),{epoch,view});
    if (id==null || epoch!==state.epoch) return;
    for (const [i,file] of allowed.entries()) {
      if (epoch!==state.epoch) return;
      if (state.active===id) feedback(q('#status'),'Загружаем файлы: '+(i+1)+' из '+allowed.length+'…');
      const body=new FormData();
      let name=file.name || 'вложение';
      if (rename && /^image\.[a-z0-9]+$/i.test(name)) name='скриншот-'+Date.now()+'-'+i+name.slice(name.lastIndexOf('.'));
      body.append('file',file,name);
      try { if(activeFiles(id).length>=12)throw new Error('В сообщении не более 12 вложений.');
        const added=await api(chatPath(id)+'/files',{method:'POST',body});if(epoch!==state.epoch)return;
        pendingFiles.set(id,[...activeFiles(id).filter(v=>v.name!==added.name),added]);if(state.active===id)renderPending();
      }
      catch(e) {problems.push(name+': '+errors(e));}
    }
    await refreshFileStrip(id);
  } catch (e) {problems.push(errors(e));}
  finally {
    if (state.uploading===job) state.uploading=null;
    if (epoch===state.epoch) {
      syncSend();
      if (state.active===id) {
        feedback(q('#status'));
        if (problems.length) showError(problems.join(' '));
      }
    }
  }
}
function syncSend() {
  const busy = currentBusy();
  const stopping = runState.get(state.active)?.status==='running';
  q('#send').hidden = Boolean(stopping);
  q('#send').disabled = busy || Boolean(state.uploading) || !state.loaded || !q('#provider').value;
  q('#stop').hidden = !stopping;
  const direct=state.providers.some(p=>String(p.id)===q('#provider').value && p.kind===pulseKind);
  q('#pulse-reset').hidden=!state.active || (!direct && !q('#pulse-provider').value);
  q('#pulse-reset').disabled=busy || Boolean(state.uploading) || !state.loaded;
  q('#new').disabled = Boolean(state.uploading);
  q('#attach').disabled = busy || Boolean(state.uploading) || !state.loaded;
}

function showMessageFiles(row,id,files) {
  if (!id || !Array.isArray(files)) return;
  const usable=files.filter(file=>typeof file?.name==='string' && file.name.length && file.name!=='..' && file.name!=='.' && !/[\\/]/.test(file.name)).slice(0,30);
  if (!usable.length) return;
  let cards=q('.message-files',row);
  if (!cards) {
    cards=element('div','message-files');
    cards.setAttribute('aria-label','Вложения сообщения');
    row.append(cards);
  }
  for (const file of usable) {
    if (Array.from(cards.children).some(link=>link.download===file.name)) continue;
    const link=downloadLink(id,file,'file-card');
    if (/\.(png|jpe?g)$/i.test(file.name)){const img=element('img','message-preview');img.alt='Предпросмотр: '+file.name;img.loading='lazy';img.src='/api'+chatPath(id)+'/preview/'+encodeURIComponent(file.name);img.onerror=()=>img.remove();link.prepend(img);}
    link.append(element('small','muted',size(file.size)));
    cards.append(link);
  }
}
function renderApprovals() {
  const box=q('#approval-overlay');
  if (!box) return;
  box.replaceChildren();
  const client=state.approvals.get(state.active);
  if (!client) return;
  const card=element('section','approval-card');
  card.append(element('strong',null,'Разрешить выполнение кода?'),element('p','muted',
    (client.skill?'Навык '+client.skill+' · ':'')+(client.tool==='python_exec'?'Python':'Bash')+' · '+sandboxAccess(client)));
  const code=element('pre','sandbox-output',client.source);
  card.append(code);
  const info=element('p','feedback');
  info.setAttribute('aria-live','polite');
  card.append(info);
  const expired=()=>Date.now()>=client.expires;
  if (expired()) {feedback(info,'Время подтверждения истекло.');box.append(card);return;}
  if (client.decision!=null) {
    feedback(info,client.decision?'Выполнение разрешено. Ждём результат…':'Запуск отклонён.');
    box.append(card); return;
  }
  const controls=element('div','file-actions');
  const choose=async approve=>{
    if (client.pending || expired() || state.active!==client.chat || state.approvals.get(client.chat)!==client) return;
    client.pending=true; yes.disabled=true; no.disabled=true;
    try {
      await api(chatPath(client.chat)+'/sandbox-approval/'+encodeURIComponent(client.id),{
        method:'POST',body:{approve},
      });
      client.decision=approve;
      if (state.active===client.chat && state.approvals.get(client.chat)===client) renderApprovals();
    } catch(e) {if (card.isConnected) feedback(info,errors(e),'error');}
    finally {client.pending=false; if (card.isConnected && !expired()) {yes.disabled=false; no.disabled=false;}}
  };
  const yes=button('Разрешить этот код',()=>choose(true),'button primary');
  const no=button('Отклонить',()=>choose(false),'button quiet');
  yes.disabled=no.disabled=Boolean(client.pending);
  controls.append(yes,no); card.append(controls); box.append(card);
}
function sandboxAccess(data) {
  const ids=Array.isArray(data.artifacts)?data.artifacts.filter(a=>typeof a==='string').slice(0,4):[];
  const mode=data.network==='artifacts'?'Зависимости: '+(ids.join(', ')||'из списка сервера')+'. Без прямого доступа в интернет.':'Без сети.';
  return /^[a-f0-9]{40}$/.test(data.clone?.commit??'')?mode+' Снимок в /workspace/repo: '+data.clone.commit+'.':mode;
}
function sandboxTrace(data) {
  const details=element('details','sandbox-result');
  details.append(element('summary',null,'Автозапуск · '+(data.tool==='python_exec'?'Python':'Bash')),
    element('p','muted',sandboxAccess(data)),element('pre','sandbox-output',String(data.source??'').slice(0,16000)));
  return details;
}
function sandboxRequest(id,data) {
  if (typeof data?.id!=='string' || typeof data?.source!=='string' ||
      !['bash_exec','python_exec'].includes(data.tool)) return;
  const timeout=Math.min(300,Math.max(1,Number(data.expires_in_seconds)||1));
  const client={id:data.id,chat:id,source:data.source,tool:data.tool,network:data.network,artifacts:data.artifacts,clone:data.clone,skill:data.skill==='bash-check'?data.skill:'',expires:Date.now()+1000*timeout};
  state.approvals.set(id,client);
  if (state.active===id) {renderApprovals(); scrollFeed(true);}
  setTimeout(()=>{
    if (state.approvals.get(id)===client && state.active===id) renderApprovals();
  },(1000*timeout)+20);
}
function sandboxResult(id,data,output) {
  const client=state.approvals.get(id);
  if (client?.id===data.id) {
    state.approvals.delete(id);
    if (state.active===id) renderApprovals();
  }
  if (state.active!==id || !output?.isConnected) return;
  const row=output.closest('.message');
  const details=element('details','sandbox-result');
  const summary={
    completed:'Песочница: выполнение завершено',failed:'Песочница: выполнение не удалось',
    denied:'Песочница: запуск отклонён',
  }[data.state] ?? 'Песочница: результат';
  details.append(element('summary',null,summary));
  if (/^[a-f0-9]{40}$/.test(data.clone_loaded?.commit??'')) details.append(element('p','muted','Снимок в /workspace/repo: '+data.clone_loaded.commit+' · файлов: '+data.clone_loaded.files));
  if (client?.id===data.id) {
    details.append(element('p','muted',client.tool==='python_exec'?'Код Python':'Код Bash'),element('pre','sandbox-output',client.source));
  }
  if (Number.isInteger(data.exit_code) && data.state!=='denied') details.append(element('p','muted','Код завершения: '+data.exit_code));
  if (data.truncated) details.append(element('p','muted','Вывод сокращён.'));
  if (data.error) details.append(element('p','feedback',errors({message:data.error},'Не удалось выполнить код.')));
  for (const [label,value] of [['Вывод (stdout)',data.stdout],['Ошибки (stderr)',data.stderr]]) {
    if (typeof value==='string' && value) details.append(element('p','muted',label),element('pre','sandbox-output',value.slice(0,50000)));
  }
  row.append(details);
  showMessageFiles(row,id,data.files);
  refreshFileStrip(id);
}
function toolStatus(data) {
  const name = {
    provider:'Модель', file_list:'Список файлов', file_read:'Чтение файла', file_write:'Запись файла',
    memory_list:'Память', execute_skill:'Навык', python_exec:'Песочница Python', bash_exec:'Песочница Bash',
  }[data.name] ?? 'Инструмент';
  const action = {running:'в работе',waiting:'ожидает подтверждения',done:'готово',failed:'ошибка'}[data.state];
  return action ? name+' · '+action : 'Обрабатываем запрос…';
}

// A browser observes a server run. It never submits the prompt again to reconnect.
function runJournal(id,run,container){
  q('.run-journal',container)?.remove();
  const details=element('details','run-journal');details.append(element('summary',null,'Журнал задачи · '+(runStatus[run.status]||run.status)));
  let cursor=0,busy=false,complete=false;
  const list=element('ol');const more=button('Показать ещё',()=>load(),'link-button');
  const error=element('small','muted');details.append(list,more,error);container.append(details);
  async function load(){
    if(!details.isConnected||busy||complete)return;
    busy=true;more.disabled=true;
    try{
      const data=await api(chatPath(id)+'/runs/'+encodeURIComponent(run.id)+'/events?after='+cursor);
      if(!details.isConnected)return;
      for(const {seq,name,data:item} of data.events??[]){
        if(!Number.isSafeInteger(seq)||seq<=cursor)continue;cursor=seq;
        // Final assistant text is already in its message; skip token-by-token repetition.
        if(name==='delta'||name==='ping')continue;
        if(name==='sandbox_auto'){const li=element('li');li.append(sandboxTrace(item));list.append(li);continue;}
        const label={pulse:'Исполнитель',status:'Состояние',sandbox_approval:'Запрос разрешения',sandbox_result:'Песочница',workspace_files:'Файлы',done:'Завершено',error:'Ошибка'}[name]||'Событие';
        const value=[item?.agent,item?.name,item?.state,item?.error].filter(x=>typeof x==='string').join(' · ');
        list.append(element('li',null,label+(value?' · '+value.slice(0,240):'')));
      }
      complete=!data.more;more.hidden=complete;if(!list.childElementCount&&complete)error.textContent='Подробных событий нет.';
    }catch(e){if(details.isConnected)error.textContent=errors(e);}finally{busy=false;more.disabled=false;}
  }
  details.ontoggle=()=>{if(details.open&&!cursor)load();};
}
async function observe(id, run, output) {
  const marker={}, epoch=state.epoch;observers.set(id,marker);
  const own=()=>observers.get(id)===marker && state.epoch===epoch;
  const visible=()=>own() && state.active===id && output?.isConnected;
  let seq=0,answer='',failures=0;
  try {
    while(own()){
      let page;
      try{page=await api(chatPath(id)+'/runs/'+encodeURIComponent(run.id)+'/events?after='+seq);failures=0;}
      catch(e){if(!own())return;if(e.status===401||e.status===403||e.status===404)throw e;
        if(visible())feedback(q('#status'),'Связь прервалась. Подключаемся к задаче повторно…');
        await new Promise(resolve=>setTimeout(resolve,Math.min(8000,500*2**Math.min(++failures,4))));continue;}
      if(!own())return;
      let dirty=false;
      for(const event of page.events??[]){
        if(!Number.isSafeInteger(event.seq)||event.seq<=seq)continue;
        seq=event.seq;const {name,data}=event;
        if(name==='delta'&&typeof data.content==='string'){if(answer.length+data.content.length>2_000_000)throw Error('Ответ превышает допустимый размер.');answer+=data.content;dirty=true;}
        if(name==='sandbox_approval')sandboxRequest(id,data);
        if(name==='sandbox_result')sandboxResult(id,data,output);
        if(!visible())continue;
        if(name==='status')feedback(q('#status'),toolStatus(data));
        if(name==='sandbox_auto')output.closest('.message')?.append(sandboxTrace(data));
        if(name==='pulse')renderPulseEvent(output,data);
        if(name==='workspace_files'){showMessageFiles(output.parentElement,id,data.files);refreshFileStrip(id);}
        if(name==='error')showError(providerError(data));
      }
      if(dirty&&visible()){const feed=q('#feed'),follow=feed.scrollHeight-feed.scrollTop-feed.clientHeight<120;output.innerHTML=md(answer);if(follow)scrollFeed(true);}
      if(page.run?.id!==run.id)throw Error('Неверный идентификатор задачи');
      runState.set(id,page.run);renderChats();syncSend();
      if(page.more)continue;
      if(page.run.status!=='running'){if(visible()){feedback(q('#status'),page.run.status==='done'?'':runStatus[page.run.status]);runJournal(id,page.run,q('#feed'));refreshFileStrip(id);}
        state.approvals.delete(id);if(state.active===id)renderApprovals();return;}
      await new Promise(resolve=>setTimeout(resolve,500));
    }
  }catch(e){if(visible())showError(errors(e));}
  finally{if(own()){observers.delete(id);syncSend();}}
}
async function send(event) {
  event.preventDefault();
  if(currentBusy()||state.uploading||!state.loaded)return;
  const startID=state.active, epoch=state.epoch, initialView=state.view;
  const prompt=q('#prompt'),content=prompt.value.trim(),files=activeFiles(startID).slice(),provider_id=q('#provider').value;
  if((!content&&!files.length)||!provider_id)return;
  if(new TextEncoder().encode(content).length>24000){showError('Сообщение превышает 24 000 байт.');return;}
  const request={content:content||'Посмотри вложения.',provider_id,model:q('#model').readOnly?'':q('#model').value.trim()};
  if(files.length)request.attachments=files.map(x=>x.name);
  if(!q('#pulse-row').hidden && q('#pulse-provider').value){request.pulse_provider_id=q('#pulse-provider').value;request.pulse_model=q('#pulse-model').value.trim();}
  if(startID){
    const prefs=currentPreferences(), previous=state.chats.find(c=>c.id===startID)?.preferences;
    if(JSON.stringify(previous)!==JSON.stringify(prefs))rememberPreferences(false);
    else flushPreferences(startID);
  }
  let id=startID;starting.add(id);pendingFiles.delete(id);renderPending();prompt.value='';state.drafts.delete(id??'');syncSend();showError('');
  try{
    if(id==null){id=await persistChat(Array.from(request.content.split('\n')[0]).slice(0,40).join(''),{epoch,view:initialView});if(id==null||epoch!==state.epoch)return;starting.add(id);}
    const run=await api(chatPath(id)+'/runs',{method:'POST',body:request});
    if(epoch!==state.epoch)return;
    runState.set(id,run);
    let output=null;
    if(state.active===id){message('user',request.content,q('#feed'),files,id);output=message('assistant','');scrollFeed(true);}
    renderChats();observe(id,run,output);
  }catch(e){
    if(epoch!==state.epoch)return;
    if(files.length)pendingFiles.set(id,files);
    state.drafts.set(id??'',content);
    if(state.active===id){if(!prompt.value)prompt.value=content;renderPending();showError(errors(e));}
  }finally{if(epoch===state.epoch){starting.delete(id);starting.delete(startID);syncSend();}}
}

async function files() {
  const id = state.active;
  if (id == null) return;
  const container = modal('Файлы чата');
  container.innerHTML = `<p class="muted">Ассистент видит файлы этого чата. Загружайте только то, что хотите использовать в текущей переписке.</p>
    <form class="upload"><label>Выберите файл<input type="file" name="file" required></label><button type="submit" class="button primary">Загрузить</button><label class="git-confirm upload-replace"><input type="checkbox" name="replace"> Заменить файл с таким же именем</label></form>
    <p class="feedback" aria-live="polite"></p><ul class="file-list"></ul><div class="file-actions"><button class="link-button" id="refresh-files" type="button">Обновить список</button><button class="link-button" id="git-workspace" type="button">Git в этом чате</button></div>
    <details class="sandbox-actions"><summary>Песочница: режимы, Bash и Python</summary>
      <p class="feedback" data-sandbox-state role="status">Проверяем подключение…</p>
      <div data-sandbox-preferences></div><h4>Разовый ручной запуск</h4><p class="muted">Код ниже запускается отдельно от агента в этой песочнице.</p>
      <form class="settings-form" id="sandbox-form">
        <label>Язык <select name="tool"><option value="python_exec">Python</option><option value="bash_exec">Bash</option></select></label>
        <label>Код <textarea name="source" rows="5" required spellcheck="false" maxlength="16000" autocomplete="off"></textarea></label>
        <div><button class="button" type="submit">Запустить код</button></div>
        <p class="feedback" aria-live="polite"></p><pre class="sandbox-output" hidden></pre>
      </form>
    </details>`;
  const list = q('.file-list',container), info = q('.feedback',container), form = q('form',container);
  const update = async () => {
    try {
      const items = await api(chatPath(id)+'/files');
      if (!list.isConnected) return;
      list.replaceChildren();
      for (const file of items ?? []) {
        const row = element('li');
        row.append(downloadLink(id,file),element('small',null,size(file.size)));
        list.append(row);
      }
      if (!list.childElementCount) list.append(element('li','muted','Файлов пока нет.'));
    } catch (e) { feedback(info,errors(e),'error'); }
  };
  q('#refresh-files',container).onclick = update;
  q('#git-workspace',container).onclick = () => gitWorkspace(id);
  form.onsubmit = event => {
    event.preventDefault();
    lock(event.submitter, async () => {
      try {
        const replacing = form.elements.replace.checked;
        const data = new FormData(form);
        data.delete('replace');
        if (replacing && !confirm('Заменить файл «'+data.get('file')?.name+'», если он уже существует?')) return;
        feedback(info,'Загружаем…');
        await api(chatPath(id)+'/files'+(replacing ? '?replace=1' : ''),{method:'POST',body:data});
        form.reset();
        feedback(info,'Файл загружен.');
        await Promise.all([update(),refreshFileStrip(id)]);
      } catch (e) { feedback(info,errors(e),'error'); }
    });
  };
  const sandboxForm = q('#sandbox-form',container);
  const sandboxInfo = q('.feedback',sandboxForm), sandboxOut = q('.sandbox-output',sandboxForm);
  const statusBox=q('[data-sandbox-state]',container), runButton=q('[type=submit]',sandboxForm);
  runButton.disabled=true;
  const refreshSandbox=async () => {
    try {
      const status=await api('/sandbox/status');
      if(!container.isConnected)return;
      statusBox.textContent=status.detail;
      runButton.disabled=!status.ready;
    } catch(e) {statusBox.textContent=errors(e);runButton.disabled=true;}
  };
  q('.sandbox-actions',container).addEventListener('toggle',event=>{if(event.target===event.currentTarget && event.target.open){void refreshSandbox();void mountSandboxPreferences(q('[data-sandbox-preferences]',container),id);}});

  sandboxForm.onsubmit = event => {
    event.preventDefault();
    const {tool,source} = Object.fromEntries(new FormData(sandboxForm));
    if (!source.trim()) return;
    lock(event.submitter, async () => {
      sandboxOut.hidden = true; sandboxOut.textContent = '';
      feedback(sandboxInfo,'Выполняем в песочнице…');
      try {
        if (!confirm('Запустить введённый код в песочнице этого чата?')) {feedback(sandboxInfo);return;}
        const result = await api(chatPath(id)+'/sandbox',{method:'POST',body:{tool,source}});
        sandboxOut.textContent = result.stdout || 'Нет вывода.';
        sandboxOut.hidden = false;
        feedback(sandboxInfo,'Код завершения: '+result.exit_code+(result.truncated ? ' · Вывод сокращён' : ''),result.exit_code !== 0 ? 'error' : '');
        await Promise.all([update(),refreshFileStrip(id)]);
      } catch (e) { feedback(sandboxInfo,errors(e),'error'); }
    });
  };
  await update();
}
function downloadLink(id,file,cls='file-download') {
  const a = element('a',cls);
  a.href = '/api'+chatPath(id)+'/files/'+encodeURIComponent(file.name);
  a.download = String(file.name);
  a.title = String(file.name);
  a.innerHTML = icon('download',16);
  a.append(element('span',null,file.name));
  return a;
}
async function refreshFileStrip(id) {
  const epoch = state.epoch, view = state.view;
  try {
    const list = await api(chatPath(id)+'/files');
    if (epoch !== state.epoch || view !== state.view || state.active !== id) return;
    const strip = q('#file-strip');
    const items = (list ?? []).slice().sort((a,b)=>a.name.localeCompare(b.name));
    strip.replaceChildren();
    for (const file of items.slice(0,4)) {
      strip.append(downloadLink(id,file,'file-chip'));
    }
    if (items.length > 4) {
      strip.append(button('+'+(items.length-4)+' файл(ов)',files,'button quiet file-chip'));
    }
    strip.hidden = !items.length;
  } catch { /* Files panel reports the storage error when open. */ }
}
function size(bytes) {
  if (!Number.isFinite(bytes)) return '';
  if (bytes < 1024) return bytes+' Б';
  if (bytes < 1024*1024) return (bytes/1024).toFixed(1)+' КБ';
  return (bytes/(1024*1024)).toFixed(1)+' МБ';
}

function settings({mode='push'}={}) {
  syncURL('/settings',mode);
  const box = setSection('settings');
  box.innerHTML = `<h1>Настройки</h1><nav class="tabs" aria-label="Разделы настроек">
    <button class="tab" data-tab="providers" type="button">Провайдеры</button>
    <button class="tab" data-tab="memory" type="button">Память</button>
    <button class="tab" data-tab="skills" type="button">Навыки</button>
    <button class="tab" data-tab="git" type="button">Git</button>
    <button class="tab" data-tab="account" type="button">Аккаунт</button>
  </nav><div class="settings-panel"></div>`;
  const panel = q('.settings-panel',box);
  function open(tabId) {
    for (const tab of box.querySelectorAll('.tab')) {
      if (tab.dataset.tab === tabId) tab.setAttribute('aria-current','page');
      else tab.removeAttribute('aria-current');
    }
    const inner = element('div');
    panel.replaceChildren(inner);
    if (tabId === 'providers') providerSettings(inner);
    else if (tabId === 'memory') memorySettings(inner);
    else if (tabId === 'skills') mountSkills(inner,{api,renderMarkdown:md,errorText:errors});
    else if (tabId === 'git') gitSettings(inner);
    else accountSettings(inner);
  }
  for (const tab of box.querySelectorAll('.tab')) tab.onclick = () => open(tab.dataset.tab);
  open('providers');
}
const providerTypes = {pulse_relay:'Pulse Relay · Dots',alibaba:'Alibaba Token Plan',deepseek:'DeepSeek',openrouter:'OpenRouter',custom:'Совместимый с OpenAI',anthropic_compatible:'Совместимый с Anthropic'};
function providerSettings(box,preset=null,note='') {
  box.innerHTML = `<h3>Провайдеры моделей</h3><div class="settings-list"></div>
    <h3 id="provider-editor-title"></h3>
    <form class="settings-form">
      <label>Название <input name="name" required maxlength="100" placeholder="Название провайдера"></label>
      <label>Провайдер <select name="kind"></select></label>
      <label id="base-row">Базовый URL <input name="base_url" type="url" autocomplete="off" placeholder="https://api.example.com/v1"><small class="muted" id="base-hint"></small></label>
      <label>Модель по умолчанию <input name="model" required maxlength="200" placeholder="Идентификатор модели у провайдера"></label>
      <label>Дополнительные модели <textarea name="saved_models" rows="2" maxlength="4000" placeholder="По одному идентификатору на строку"></textarea></label>
      <label>Ключ API <input name="api_key" type="password" maxlength="4096" autocomplete="new-password" spellcheck="false"></label>
      <small class="muted" id="key-hint"></small><div class="form-actions"><button class="button primary" type="submit">Сохранить провайдера</button></div>
      <p class="feedback" aria-live="polite"></p>
    </form>`;
  const form = q('form',box), info = q('.feedback',box);
  const title = q('#provider-editor-title',box);
  const providerName = preset ? 'Провайдер: '+preset.name : 'Добавить провайдера';
  title.textContent = providerName;
  for (const [value,name] of Object.entries(providerTypes)) form.elements.kind.add(new Option(name,value));
  form.elements.kind.value = preset?.kind ?? 'deepseek';
  form.elements.name.value = preset?.name ?? '';
  form.elements.model.value = preset?.model ?? '';
  if(preset){
    const choices=form.elements.saved_models;
    if(catalog.has(preset.id))choices.value=catalog.get(preset.id).join('\n');
    else{choices.disabled=true;api('/providers/'+encodeURIComponent(preset.id)+'/models').then(r=>{if(!choices.isConnected)return;catalog.set(preset.id,r.models);choices.value=r.models.join('\n');choices.disabled=false;}).catch(()=>{choices.placeholder='Список недоступен, прежние модели сохранены';});}
  }
  form.elements.base_url.value = preset?.base_url ?? '';
  q('#key-hint',box).textContent = preset?.has_key ? 'Ключ уже сохранён. Оставьте поле пустым, чтобы его не менять, или введите новый.' : 'Ключ хранится на сервере и после сохранения не отображается.';
  feedback(info,note);
  const updateBase = () => {
    const kind=form.elements.kind.value;
    const pulse=kind===pulseKind;
    const custom=kind==='custom' || pulse;
    const anthropic=kind==='anthropic_compatible';
    const field=form.elements.base_url;
    q('#base-row',box).hidden = !(custom || anthropic);
    field.required = custom;
    field.placeholder = anthropic ? 'https://api.anthropic.com/v1' : pulse ? 'https://pulse.example.com/v1' : 'https://api.example.com/v1';
    if (pulse) form.elements.model.setAttribute('list','pulse-models');
    else form.elements.model.removeAttribute('list');
    const hint=q('#base-hint',box);
    hint.textContent=pulse?'Укажите публичный адрес Relay и его API_KEY. Модель и уровень рассуждений задаются вместе, например gpt-6.2-astra-ultra.':
      anthropic?'По умолчанию используется API Anthropic. Можно указать базовый адрес или полный адрес /v1/messages.':
      'Публичный домен или IP, при необходимости с портом. Локальные адреса недоступны.';
    if (/^http:\/\//i.test(field.value.trim())) hint.textContent+=' Внимание! HTTP передаёт ключ и переписку без шифрования.';

    let current=(field.value.trim() || (anthropic ? 'https://api.anthropic.com/v1' : '')).replace(/\/+$/,'');
    if (anthropic && current) {
      current=current.replace(/\/v1\/messages$/,'/v1');
      if (!current.endsWith('/v1')) current+='/v1';
    }
    if (pulse && current) {
      current=current.replace(/\/chat\/completions$/,'');
      if (!current.endsWith('/v1')) current+='/v1';
    }
    const previous=String(preset?.base_url ?? '').replace(/\/+$/,'');
    form.elements.api_key.required = !preset?.has_key || preset.kind!==kind || ((custom || anthropic) && current!==previous);
  };
  form.elements.kind.onchange = () => {
    if (form.elements.kind.value===pulseKind) {
      if (!form.elements.model.value) form.elements.model.value=defaultPulseModel;
      if (!form.elements.name.value) form.elements.name.value='Pulse Relay';
    }
    updateBase();
  };
  form.elements.base_url.oninput = updateBase;
  updateBase();
  if (preset) q('.form-actions',box).append(button('Отменить редактирование',()=>providerSettings(box),'button quiet'));
  form.onsubmit = event => {
    event.preventDefault();
    let body = Object.fromEntries(new FormData(form));
    const choices=body.saved_models?.split(/[,\s]+/).filter(Boolean);delete body.saved_models;
    if(choices && (choices.length>32||choices.some(m=>!/^[-a-zA-Z0-9_/:.]{1,200}$/.test(m)))){feedback(info,'Проверьте список моделей (до 32 идентификаторов).','error');return;}
    if (body.api_key === '') delete body.api_key;
    if (body.kind !== 'custom' && body.kind !== 'anthropic_compatible' && body.kind!==pulseKind) delete body.base_url;
    if (body.base_url) {
      try {
        const url = new URL(body.base_url);
        if (!['https:','http:'].includes(url.protocol) || url.username || url.password || url.search || url.hash) throw new Error();
      } catch {
        feedback(info,'Укажите HTTP(S)-адрес API без логина, пароля, параметров и фрагмента.','error');
        return;
      }
    }
    lock(event.submitter, async () => {
      try {
        const saved=await api('/providers'+(preset ? '/'+encodeURIComponent(preset.id) : ''),{method:preset?'PUT':'POST',body});
        if(choices&&(choices.length || catalog.has(saved.id))){await api('/providers/'+encodeURIComponent(saved.id)+'/models',{method:'PUT',body:{models:choices}});catalog.set(saved.id,choices);}
        body = null;
        form.elements.api_key.value = '';
        state.providers = await api('/providers') ?? [];
        renderProviders();
        if (box.isConnected) providerSettings(box,null,'Провайдер сохранён.');
      } catch (e) {
        body = null;
        form.elements.api_key.value = '';
        feedback(info,errors(e),'error');
      }
    });
  };
  const list = q('.settings-list',box);
  for (const provider of state.providers) {
    const row = element('div','settings-item');
    const desc = element('div','settings-value');
    desc.append(element('strong',null,provider.name),element('small',null,[providerTypes[provider.kind] ?? provider.kind,provider.model,provider.has_key?'Ключ сохранён':null].filter(Boolean).join(' · ')));
    if (provider.shared) {
      desc.append(element('small','muted','Вам предоставлен доступ. Ключ скрыт, изменить настройки может только владелец.'));
      row.append(desc); list.append(row); continue;
    }
    row.append(desc,button('Изменить',()=>{providerSettings(box,provider); q('input[name=name]',box).focus();},'button quiet'));
    if (provider.kind===pulseKind) {
      const result=element('small','muted');
      result.setAttribute('role','status');
      desc.append(result);
      const guide=element('a',null,'Как подключить Dot');
      guide.href='https://github.com/Beykus-Y/goloom/blob/main/docs/PULSE.md';
      guide.target='_blank';
      guide.rel='noopener noreferrer';
      desc.append(guide);
      const check=button('Проверить Pulse',()=>lock(check,async()=>{
        result.textContent='Подключение…';
        try {
          const info=await api('/providers/'+encodeURIComponent(provider.id)+'/pulse');
          if (!box.isConnected) return;
          pulseModels(info.models);
          const stats=info.subscriptions==null?'Метрики недоступны':
            'Подписок MCP — '+info.subscriptions+' · Свободно — '+info.warm+' · Активных сессий — '+info.active_sessions;
          result.textContent='Моделей в каталоге — '+info.models.length+' · '+stats+(info.subscriptions===0?' · Подключите Dot к /mcp.':'');
        } catch(e) { result.textContent=errors(e); }
      }),'button quiet');
      const replenish=button('Пополнить пул',()=>{
        if (!confirm('Запросить запуск недостающих субагентов по настройкам Pulse Relay? Это может расходовать квоту Dots.')) return;
        lock(replenish,async()=>{
          try {
            const reply=await api('/providers/'+encodeURIComponent(provider.id)+'/pulse/replenish',{method:'POST',body:{confirm:true}});
            result.textContent=reply.requested?'Запрошено исполнителей — '+reply.requested+'. Проверьте состояние через несколько секунд.':'Свободные места заполнены, уже запрошены или пул отключён.';
          } catch(e) {result.textContent=errors(e);}
        });
      },'button quiet');
      row.append(check,replenish);
    }
    const remove = button('Удалить',()=>{
      if (!confirm('Удалить этого провайдера?')) return;
      lock(remove, async () => {
        try {
          await api('/providers/'+encodeURIComponent(provider.id),{method:'DELETE'});
          state.providers = state.providers.filter(x=>x.id !== provider.id);
          renderProviders();
          if (box.isConnected) providerSettings(box,null,'Провайдер удалён.');
        } catch (e) { feedback(info,errors(e),'error'); }
      });
    },'button quiet');
    row.append(remove); list.append(row);
  }
  if (!list.childElementCount) list.append(element('p','muted','Провайдеры не настроены.'));
}

async function memorySettings(box) {
  box.innerHTML = `<h3>Персонализация</h3><p class="muted">Инструкции и сохранённые факты передаются модели вместе с запросами. Не сохраняйте здесь пароли, токены и другие секретные данные.</p>
    <form class="settings-form" id="instructions-form"><label>Системные инструкции<textarea name="instructions" rows="4" maxlength="8000" disabled></textarea></label>
      <div><button class="button primary" type="submit" disabled>Сохранить инструкции</button></div><p class="feedback" aria-live="polite"></p></form>
    <h3>Сохранённые факты</h3><div class="settings-list"></div>
    <form class="settings-form" id="fact-form"><label>Новый факт<input name="content" required maxlength="2000"></label>
    <div><button class="button" type="submit">Сохранить факт</button></div><p class="feedback" aria-live="polite"></p></form>`;
  const instructions = q('#instructions-form',box), list = q('.settings-list',box), facts = q('#fact-form',box);
  const info = q('.feedback',facts), settingsFeedback = q('.feedback',instructions);
  async function fetchFacts() {
    try {
      const result = await api('/memory');
      if (!list.isConnected) return;
      list.replaceChildren();
      for (const fact of result ?? []) {
        const row = element('div','settings-item');
        row.append(element('p','settings-value',fact.content));
        const remove = button('Удалить',()=>lock(remove,async()=>{
          try {
            await api('/memory/'+encodeURIComponent(fact.id),{method:'DELETE'});
            await fetchFacts();
          } catch (e) { feedback(info,errors(e),'error'); }
        }),'button quiet');
        row.append(remove); list.append(row);
      }
      if (!list.childElementCount) list.append(element('p','muted','Сохранённых фактов пока нет.'));
    } catch (e) { feedback(info,errors(e),'error'); }
  }
  instructions.onsubmit = event => {
    event.preventDefault();
    lock(event.submitter,async()=>{
      try {
        await api('/settings',{method:'PUT',body:{instructions:instructions.elements.instructions.value}});
        feedback(settingsFeedback,'Инструкции сохранены.');
      } catch (e) { feedback(settingsFeedback,errors(e),'error'); }
    });
  };
  facts.onsubmit = event => {
    event.preventDefault();
    lock(event.submitter,async()=>{
      const content = facts.elements.content.value.trim();
      if (!content) return;
      try {
        await api('/memory',{method:'POST',body:{content}});
        facts.reset(); feedback(info,'Факт сохранён.'); await fetchFacts();
      } catch (e) { feedback(info,errors(e),'error'); }
    });
  };
  await Promise.all([fetchFacts(),defer(async()=>{
    try {
      const cfg = await api('/settings');
      instructions.elements.instructions.value = cfg?.instructions ?? '';
      instructions.elements.instructions.disabled = false;
      q('button',instructions).disabled = false;
    } catch(e) { feedback(settingsFeedback,errors(e),'error'); }
  })]);
}

function listedRepos(config) {
  return Array.isArray(config?.allowed_repos) ? config.allowed_repos.filter(x=>typeof x === 'string') : [];
}

async function gitSettings(box) {
  box.append(element('p','loading','Загружаем настройки Git…'));
  try {
    const config = await api('/git/settings');
    if (!box.isConnected) return;
    box.innerHTML = `<h3>Доступ к репозиториям GitHub</h3>
      <p class="muted" id="git-config"></p>
      <form class="settings-form">
        <label>Имя автора <input name="author_name" autocomplete="off" maxlength="160" required></label>
        <label>Почта автора <input name="author_email" type="email" autocomplete="off" maxlength="254" required></label>
        <label>Персональный токен доступа <input name="api_key" type="password" maxlength="4096" autocomplete="new-password" spellcheck="false"></label>
        <small class="muted" id="git-key-state"></small>
        <div class="form-actions"><button type="submit" class="button primary">Сохранить настройки Git</button></div>
        <p class="feedback" aria-live="polite"></p>
      </form>`;
    q('#git-config',box).textContent = config.public_read
      ? 'Публичные репозитории можно читать без токена. Для записи сохраните токен и выберите режим доступа в чате: «Файлы и инструменты → Git в этом чате».'
      : config.enabled ? 'Доступны репозитории, разрешённые администратором. Режим записи выбирается отдельно в каждом чате.' : 'Администратор не включил интеграцию с GitHub.';
    const form = q('form',box), info = q('.feedback',box);
    const keyState = q('#git-key-state',box);
    form.elements.author_name.value = config.author_name ?? '';
    form.elements.author_email.value = config.author_email ?? '';
    function sync(hasKey) {
      keyState.textContent = hasKey ? 'Токен сохранён. Оставьте поле пустым, чтобы его не менять, или введите новый.' : 'Используйте токен с доступом только к нужным репозиториям. После сохранения GoLoom не показывает токен.';
      remove.hidden = !hasKey;
    }
    function save(removeKey=false,submitter) {
      lock(submitter,async()=>{
        const {author_name,author_email,api_key} = Object.fromEntries(new FormData(form));
        const body = {author_name,author_email};
        if (removeKey) body.api_key = '';
        else if (api_key.trim()) body.api_key = api_key;
        form.elements.api_key.value = '';
        try {
          const result = await api('/git/settings',{method:'PUT',body});
          if (!box.isConnected) return;
          const saved = result?.has_key ?? (removeKey ? false : Boolean(api_key || config.has_key));
          config.has_key = saved;
          sync(saved);
          feedback(info,removeKey ? 'Токен GitHub удалён.' : 'Настройки Git сохранены.');
        } catch(e) { feedback(info,errors(e),'error'); }
      });
    }
    const remove = button('Удалить токен',()=>{
      if (confirm('Удалить сохранённый токен GitHub?')) save(true,remove);
    },'button quiet');
    q('.form-actions',box).append(remove);
    sync(config.has_key);
    if (!config.enabled) Array.from(form.elements).forEach(e=>e.disabled=true);
    form.onsubmit = event => {
      event.preventDefault();
      save(false,event.submitter);
    };
  } catch(e) {
    if (box.isConnected) box.replaceChildren(element('p','feedback',errors(e)));
  }
}

async function gitWorkspace(id) {
  const box = modal('Git в этом чате');
  box.innerHTML = `<div class="file-actions"><button type="button" class="link-button" id="git-back">← Файлы чата</button><button type="button" class="link-button" id="git-account">Настройки Git</button></div>`;
  q('#git-back',box).onclick = files;
  q('#git-account',box).onclick = () => gitSettings(modal('Настройки Git'));
  const panel = element('div','git-panel');
  const current = element('p','loading','Загружаем состояние Git…');
  panel.append(current); box.append(panel);
  const endpoint = chatPath(id)+'/git';
  const live = () => panel.isConnected;
  let config;
  try {
    config = await api('/git/settings');
    if (!live()) return;
  } catch (e) {
    if (live()) feedback(current,errors(e),'error');
    return;
  }
  if (!config.enabled || !config.has_key && !config.public_read) {
    feedback(current,config.enabled ? 'Сначала добавьте токен GitHub в настройках Git.' : 'Интеграция с GitHub на этом сервере отключена.');
    return;
  }

  panel.replaceChildren();
  const statusArea = element('div','git-status');
  const info = element('p','feedback');
  info.setAttribute('aria-live','polite');
  const reload = button('Обновить состояние Git',()=>refresh(reload),'button quiet');
  panel.append(info,statusArea,reload);

  function importForm() {
    const wrapper = element('div');
    wrapper.innerHTML = `<h3>Импортировать снимок репозитория</h3>
      <p class="muted">Подключает снимок публичного репозитория к этому чату. Ранее загруженные файлы сохраняются и не попадут в коммит. Исходники во вложенных папках подгружаются по запросу.</p>
      <form class="settings-form">
        <label>Репозиторий ${config.public_read ? '<input name="repo" maxlength="140" autocomplete="off" spellcheck="false" placeholder="владелец/репозиторий" required>' : '<select name="repo" required></select>'}</label>
        <label>Ветка <input name="branch" value="main" maxlength="200" required></label>
        <div><button class="button primary" type="submit">Импортировать файлы</button></div>
      </form>`;
    const form = q('form',wrapper);
    if (!config.public_read) {
      for (const repo of listedRepos(config)) form.elements.repo.add(new Option(repo,repo));
      if (!form.elements.repo.options.length) {
        form.hidden = true;
        wrapper.append(element('p','muted','Нет репозиториев, разрешённых для импорта.'));
      }
    }
    form.onsubmit = event => {
      event.preventDefault();
      lock(event.submitter,async()=>{
        try {
          feedback(info,'Импортируем файлы…');
          let {repo,branch} = Object.fromEntries(new FormData(form));
          repo=repo.trim(); branch=branch.trim();
          if (config.public_read && !/^[a-z0-9][a-z0-9-]{0,38}\/[a-z0-9_.-]{1,100}$/i.test(repo)) {
            feedback(info,'Укажи GitHub-репозиторий в формате владелец/репозиторий.','error');
            return;
          }
          const result = await api(endpoint+'/import',{method:'POST',body:{repo,branch}});
          if (!live()) return;
          await Promise.all([refresh(),refreshFileStrip(id)]);
          if (live() && Number.isInteger(result?.available)) {
            feedback(info,'Снимок подключён. Файлов в корне доступно: '+result.available+'. Вложения чата не изменились.');
          } else if (live() && Number.isInteger(result?.imported)) {
            feedback(info,'Импортировано: '+result.imported+' · Пропущено: '+(result.skipped ?? 0)+'.');
          }
        } catch(e) { if (live()) feedback(info,errors(e),'error'); }
      });
    };
    statusArea.append(wrapper);
  }
  let gitView=0;
  async function refresh(submitter) {
    const version=++gitView;
    return lock(submitter,async()=>{
      if (!live()) return;
      const keepWorkflowOpen=Boolean(statusArea.querySelector('.git-workflow')?.open);
      feedback(info,'Проверяем состояние рабочей папки…');
      statusArea.replaceChildren();
      try {
        const status = await api(endpoint+'/status');
        if (!live()||version!==gitView) return;
        feedback(info);
        if (!status?.repo) importForm();
        else {
          const workflow=await api(endpoint+'/workflow').catch(()=>null);
          if (!live()||version!==gitView) return;
          preview(status,workflow);
          if (keepWorkflowOpen) {const details=statusArea.querySelector('.git-workflow');if(details) details.open=true;}
        }
      } catch(e) {
        if (!live()||version!==gitView) return;
        if (e.status === 404) {feedback(info); importForm();}
        else feedback(info,errors(e),'error');
      }
    });
  }
  function preview(status,workflow) {
    const permissions=element('section');
    statusArea.replaceChildren(permissions);
    mountGitWorkflow(permissions,id,status,workflow,async message=>{
      await refresh();
      if(live())feedback(info,message);
    });
    const ident = element('p','git-identity');
    ident.append(element('strong',null,status.repo),element('span',null,' / '+status.branch));
    const changes = Array.isArray(status.changes) ? status.changes : [];
    const eligible = change => change.status === 'new' || change.status === 'modified';
    const total = changes.filter(eligible).length;
    statusArea.append(element('h3',null,'Предпросмотр локальных изменений'),ident);
    if (status.expected_head) statusArea.append(element('p','muted git-head','Базовый коммит: '+status.expected_head));
    if (!changes.length) {
      statusArea.append(element('p','muted','Нет изменений для отправки.'));
      return;
    }
    const list = element('ul','file-list');
    const diffBox = element('div','git-diff');
    const diffTitle = element('p','message-label');
    const diffCode = element('pre','sandbox-output');
    diffBox.append(diffTitle,diffCode);
    diffBox.hidden = true;
    let selection = 0;
    for (const change of changes) {
      const row = element('li');
      const name = element('span','settings-value',change.name);
      const labels = {new:'Новый',modified:'Изменён',protected:'Защищён · не отправится',too_large:'Слишком большой · не отправится'};
      const label = element('small','muted',labels[change.status] ?? 'Не отправится');
      const open = button('Разница',async()=>{
        const marker = ++selection;
        diffTitle.textContent = 'Разница: '+change.name;
        diffCode.textContent = 'Загружаем разницу…';
        diffBox.hidden = false;
        try {
          const result = await api(endpoint+'/diff?name='+encodeURIComponent(change.name));
          if (diffBox.isConnected && marker === selection) diffCode.textContent = result.diff || 'Текстовое сравнение недоступно.';
        } catch (e) { if (diffBox.isConnected && marker === selection) diffCode.textContent = errors(e); }
      },'button quiet');
      open.setAttribute('aria-label','Показать изменения файла '+change.name);
      row.append(name,label);
      if (eligible(change)) row.append(open);
      list.append(row);
    }
    statusArea.append(list,diffBox);
    if (!total) {
      statusArea.append(element('p','muted','Ни один из этих файлов нельзя отправить.'));
      return;
    }
    if (!config.has_key || status.can_write!==true || !workflow?.enabled || workflow.repo!==status.repo || workflow.branch!==status.branch || !workflow.feature_branch || workflow.branch===workflow.base || workflow.pending) {
      statusArea.append(element('p','muted','Просмотр доступен. Для отправки подключите токен и разрешите запись в «Ветки, pull request и права агента», затем создайте или выберите рабочую ветку.'));
      return;
    }
    if (!status.expected_head || !status.preview_id) {
      statusArea.append(element('p','muted','Предпросмотр устарел. Перед отправкой обновите состояние Git.'));
      return;
    }
    const form = element('form','settings-form git-push');
    form.innerHTML = `<label>Сообщение коммита <input name="message" maxlength="120" required></label>
      <label class="git-confirm"><input type="checkbox" name="confirm" required> Я проверил изменения и хочу отправить их в указанную ветку.</label>
      <div><button class="button primary" type="submit">Создать коммит и отправить</button></div>`;
    statusArea.append(form);
    form.onsubmit = event => {
      event.preventDefault();
      if (!form.elements.confirm.checked) return;
      const message = form.elements.message.value.trim();
      if (!message) return;
      if (new TextEncoder().encode(message).length > 120) {feedback(info,'Сообщение коммита должно быть не длиннее 120 байт в UTF-8.','error'); return;}
      if (!confirm('Отправить изменения ('+total+') в '+status.repo+' / '+status.branch+'?')) return;
      lock(event.submitter,async()=>{
        try {
          feedback(info,'Отправляем проверенные изменения…');
          const result = await api(endpoint+'/workflow',{method:'POST',body:{
            action:'push',expected_head:status.expected_head, preview_id:status.preview_id, message, confirm:true
          }});
          if (!live()) return;
          await refresh();
          if (live()) {
            const success = result?.commit ? 'Отправлен коммит '+result.commit+'.' : 'Изменения отправлены.';
            feedback(info,success+(result?.warning ? ' Локальный снимок не обновился. Импортируйте репозиторий в новый чат.' : ''));
          }
        } catch(e) {
          if (live()) {
            form.elements.confirm.checked = false;
            feedback(info,errors(e)+' Перед повтором обновите состояние и ещё раз проверьте изменения.','error');
          }
        }
      });
    };
  }
  await refresh();
}

function endSession(note='') {
  ++state.epoch;
  state.busy?.controller.abort(); state.busy = null;
  state.approvals.clear(); state.uploading=null;
  state.user = null; state.chats = []; state.providers = [];
  state.drafts.clear(); clearPreferences(); pulseResets.clear(); pendingFiles.clear(); runState.clear(); observers.clear(); starting.clear(); catalog.clear();
  loginPage('login',note);
}
window.addEventListener('goloom:session-expired',()=>{
  if (state.user) endSession('Сеанс завершён. Войдите снова.');
});

function accountSettings(box) {
  box.append(element('h3',null,'Аккаунт'),element('p','muted',state.user.email),element('p','muted',roleText(state.user.role)),element('p','version-label muted',versionLabel(state.version)));
  const info = element('p','feedback');
  info.setAttribute('aria-live','polite');
  const logOut = button('Выйти',()=>lock(logOut,async()=>{
    try {
      await api('/auth/logout',{method:'POST'});
      endSession();
    } catch (e) { feedback(info,errors(e),'error'); }
  }));
  box.append(logOut,info);
}

function boot() {
  app.replaceChildren(element('p','startup','Открываем GoLoom…'));
  api('/version').then(version=>{state.version=version; updateVersion();}).catch(()=>{});
  const address = new URL(location.href);
  const fragment = new URLSearchParams(address.hash.slice(1));
  const invite = fragment.get('invite') ?? address.searchParams.get('invite') ?? '';
  if (address.searchParams.has('invite') || fragment.has('invite')) {
    address.searchParams.delete('invite');
    fragment.delete('invite');
    history.replaceState(null,'',address.pathname+address.search+(fragment.size ? '#'+fragment.toString() : ''));
  }
  api('/me').then(start).catch(e=>{
    if (e.status === 401) loginPage(invite ? 'register' : 'login','',invite);
    else {
      const panel = element('main','startup');
      panel.append(element('p',null,errors(e,'GoLoom временно недоступен.')),button('Повторить',boot));
      app.replaceChildren(panel);
    }
  });
}
boot();
