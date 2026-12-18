import {api, readEvents} from './api.js';
import {errorText as errors, providerError} from './errors.js';
import {mountAdmin, roleText} from './admin.js';
import {markdownRenderer} from './markdown.js';
import 'katex/dist/katex.min.css';
import './style.css';

const md = markdownRenderer(window);
const app = document.querySelector('#app');
const state = { version:null, user:null, chats:[], providers:[], active:null, busy:null, epoch:0, view:0, loaded:true, drafts:new Map(), models:new Map() };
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
        <button type="button" class="button quiet files-button" id="files">${icon('attach',17)} <span>Файлы</span></button>
      </header>
      <div id="file-strip" class="file-strip" aria-label="Файлы чата для скачивания" hidden></div>
      <section id="feed" aria-label="Переписка" tabindex="0"></section>
      <section class="composer-area">
        <p id="error" class="feedback" aria-live="polite"></p>
        <div class="tool-status" id="status" role="status"></div>
        <form class="composer">
          <label class="sr-only" for="prompt">Сообщение</label><textarea id="prompt" name="message" rows="2" placeholder="Чем помочь?" required></textarea>
          <div class="composer-bar">
            <label class="sr-only" for="provider">Провайдер</label><select id="provider" class="provider" aria-label="Провайдер"></select>
            <label class="sr-only" for="model">Идентификатор модели</label><input id="model" class="model" name="model" placeholder="Модель по умолчанию" autocomplete="off" maxlength="200">
            <button type="submit" class="send" id="send" aria-label="Отправить сообщение" title="Отправить сообщение">${icon('up')}</button>
            <button type="button" class="send" id="stop" aria-label="Остановить ответ" title="Остановить ответ" hidden>${icon('stop')}</button>
          </div>
        </form>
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
    nav.onclick = () => nav.dataset.section === 'settings' ? settings() : nav.dataset.section === 'admin' ? adminPage() : setSection('chat');
  }
  updateVersion();
  q('#files').onclick = files;
  q('#dialog-close').onclick = () => q('#dialog').close();
  q('#dialog').onclose = () => q('#dialog-body').replaceChildren();
  q('.composer').onsubmit = send;
  q('#stop').onclick = () => state.busy?.controller.abort();
  q('#prompt').onkeydown = e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      if (!state.busy) q('.composer').requestSubmit();
    }
  };
  q('#prompt').oninput = e => state.drafts.set(state.active ?? '', e.target.value);
  q('#model').oninput = e => state.models.set(q('#provider').value, e.target.value);
  q('#provider').onchange = providerDefaults;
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
function adminPage() {
  if (!isAdmin()) return;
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
  state.chats = []; state.providers = []; state.active = null; state.loaded = true;
  state.drafts.clear(); state.models.clear();
  const epoch = ++state.epoch;
  shell();
  renderChats(); renderProviders(); resetFeed();
  const [chats, providers] = await Promise.allSettled([api('/chats'),api('/providers')]);
  if (epoch !== state.epoch) return;
  if ([chats,providers].some(r => r.status === 'rejected' && r.reason?.status === 401)) {
    endSession('Войдите снова.');
    return;
  }
  if (chats.status === 'fulfilled') state.chats = chats.value ?? [];
  if (providers.status === 'fulfilled') state.providers = providers.value ?? [];
  renderChats(); renderProviders();
  const problem = [chats,providers].find(r=>r.status === 'rejected');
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
    if (chat.id === state.active) b.setAttribute('aria-current','page');
    container.append(b);
  }
  if (!state.chats.length) container.append(element('p','rail-empty','Чатов пока нет.'));
}
function providerDefaults() {
  const selected = q('#provider').value;
  const p = state.providers.find(provider => String(provider.id) === selected);
  const model = q('#model');
  model.value = p?.shared ? (p.model ?? '') : state.models.get(selected) ?? p?.model ?? '';
  model.readOnly = Boolean(p?.shared);
  model.title = p?.shared ? 'Модель задана владельцем провайдера' : '';
  model.placeholder = p?.model || 'Модель по умолчанию';
  syncSend();
}
function renderProviders() {
  const list = q('#provider');
  const current = list.value;
  list.replaceChildren();
  for (const provider of state.providers) list.add(new Option(provider.name+(provider.shared ? ' · Общий' : ''),String(provider.id)));
  if (!list.options.length) {
    list.add(new Option('Нет провайдера',''));
  } else if (Array.from(list.options).some(option => option.value === current)) list.value = current;
  list.disabled = !state.providers.length;
  providerDefaults();
}

function resetFeed() {
  const feed = q('#feed');
  feed.replaceChildren();
  const chat = state.chats.find(x => x.id === state.active);
  q('#title').textContent = chat?.title || 'GoLoom';
  q('#files').disabled = !chat;
  q('#file-strip').replaceChildren();
  q('#file-strip').hidden = true;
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
  start.append(element('span','landing-mark'),element('h1',null,'Начните переписку'),element('p',null,'Напишите сообщение или прикрепите файлы в разделе «Файлы».'));
  start.firstChild.innerHTML = icon('chat',24);
  feed.append(start);
}
function scrollFeed(force=false) {
  const feed = q('#feed');
  if (force || feed.scrollHeight - feed.scrollTop - feed.clientHeight < 120) feed.scrollTop = feed.scrollHeight;
}
function message(role, content, parent=q('#feed')) {
  q('.landing',parent)?.remove();
  const row = element('article', 'message ' + (role === 'assistant' ? 'assistant' : role === 'user' ? 'user' : 'tool'));
  const title = role === 'assistant' ? 'Ассистент' : role === 'user' ? 'Вы' : 'Инструмент';
  row.append(element('p','message-label',title));
  const body = element('div','message-body');
  if (role === 'assistant') body.innerHTML = md(content);
  else body.textContent = content;
  row.append(body);
  parent.append(row);
  return body;
}
async function openChat(id, {navigate=true}={}) {
  const epoch = state.epoch;
  const view = ++state.view;
  if (navigate) setSection('chat');
  state.active = id;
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
    const messages = await api(chatPath(id) + '/messages');
    if (epoch !== state.epoch || view !== state.view) return;
    loading.remove();
    for (const entry of messages ?? []) message(entry.role,entry.content,feed);
    emptyChat(); scrollFeed(true);
  } catch (e) {
    if (epoch !== state.epoch || view !== state.view) return;
    loading.remove(); showError(errors(e)); emptyChat();
  } finally {
    if (epoch === state.epoch && view === state.view) {state.loaded = true; syncSend();}
  }
}
async function createChat() {
  if (state.busy) return;
  const epoch = state.epoch;
  await lock(q('#new'), async () => {
    try {
      const chat = await api('/chats',{method:'POST',body:{title:'Новый чат'}});
      if (epoch !== state.epoch) return;
      state.chats.unshift(chat);
      await openChat(chat.id);
      q('#prompt').focus();
    } catch (e) { if (epoch === state.epoch) showError(errors(e)); }
  });
}
function syncSend() {
  const busy = Boolean(state.busy);
  const stopping = state.busy?.phase === 'stream';
  q('#send').hidden = Boolean(stopping);
  q('#send').disabled = busy || !state.loaded || !q('#provider').value;
  q('#stop').hidden = !stopping;
  q('#new').disabled = busy;
}

function toolStatus(data) {
  const name = {
    provider:'Модель', file_list:'Список файлов', file_read:'Чтение файла', file_write:'Запись файла',
    memory_list:'Память', execute_skill:'Шаблон задачи',
  }[data.name] ?? 'Инструмент';
  const action = {running:'в работе',done:'готово',failed:'ошибка'}[data.state];
  return action ? name+' · '+action : 'Обрабатываем запрос…';
}

async function send(event) {
  event.preventDefault();
  if (state.busy || !state.loaded) return;
  const prompt = q('#prompt'), provider_id = q('#provider').value, model = q('#model').readOnly ? '' : q('#model').value.trim(), content = prompt.value.trim();
  if (!content || !provider_id) return;
  if (new TextEncoder().encode(content).length > 24000) {showError('Сообщение превышает 24 000 байт в кодировке UTF-8.'); return;}
  const epoch = state.epoch;
  const controller = new AbortController();
  const run = {controller, phase:'starting'};
  state.busy = run;
  syncSend(); showError('');
  let id = state.active, view;
  let answer = '', status = '', cancelled = false, output = null;
  let failure = '', dispatched = false, rendered = false;
  let frame = 0;
  try {
    if (id == null) {
      const firstText = content.split('\n')[0];
      const title = Array.from(firstText).slice(0,40).join('');
      const chat = await api('/chats',{method:'POST',signal:controller.signal,body:{title}});
      if (epoch !== state.epoch) return;
      state.chats.unshift(chat);
      if (state.active == null) {
        state.active = chat.id; ++state.view;
        const draft = state.drafts.get('');
        if (draft) state.drafts.set(chat.id,draft);
        resetFeed(); renderChats(); drawer(false); refreshFileStrip(chat.id);
      } else renderChats();
      state.drafts.delete('');
      id = chat.id;
    }
    view = state.view;
    if (state.active === id) {
      if (prompt.value.trim() === content) prompt.value = '';
      if (state.drafts.get(id)?.trim() === content) state.drafts.delete(id);
      message('user',content);
      output = message('assistant','');
      scrollFeed(true);
    }
    run.phase = 'stream'; syncSend();
    if (state.active === id && state.view === view) feedback(q('#status'),'Подключаемся к модели…');
    const streamRequest = api(chatPath(id) + '/messages',{method:'POST',signal:controller.signal,body:{content,provider_id,model},stream:true});
    dispatched = true;
    const stream = await streamRequest;
    const update = () => {
      frame = 0;
      if (epoch !== state.epoch || state.active !== id || view !== state.view || !output?.isConnected) return;
      const feed = q('#feed');
      const follow = feed.scrollHeight - feed.scrollTop - feed.clientHeight < 120;
      output.innerHTML = md(answer);
      if (follow) scrollFeed(true);
      feedback(q('#status'),status);
    };
    await readEvents(stream,(type,data) => {
      if (type === 'delta' && typeof data.content === 'string') {
        answer += data.content;
        if (answer.length > 2_000_000) throw new Error('Ответ превышает допустимый размер.');
        status = '';
      }
      if (type === 'status') status = toolStatus(data);
      if (type === 'error') throw new Error(providerError(data));
      if (!frame) frame = requestAnimationFrame(update);
    });
    if (frame) { cancelAnimationFrame(frame); frame = 0; }
    update(); rendered = true;
  } catch (e) {
    cancelled = controller.signal.aborted;
    failure = cancelled ? 'Генерация остановлена.' : errors(e);
    if (epoch === state.epoch && state.active === id && view === state.view && output?.isConnected) {
      output.innerHTML = md(answer);
      if (!answer) output.parentElement.remove();
    }
  } finally {
    if (frame) cancelAnimationFrame(frame);
    if (state.busy === run) state.busy = null;
    if (epoch === state.epoch && q('#prompt')) {
      syncSend();
      if (state.active === id && id != null) refreshFileStrip(id);
      if (state.active === id && (view === undefined || view === state.view)) {
        feedback(q('#status'));
        if (failure) {
          showError(failure);
          if ((!dispatched || !answer) && !prompt.value && !cancelled) {
            prompt.value = content;
            state.drafts.set(id ?? '',content);
          }
        }
      } else if (id != null && state.active === id && (dispatched || rendered)) {
        await openChat(id,{navigate:false});
      }
    }
  }
}

async function files() {
  const id = state.active;
  if (id == null) return;
  const container = modal('Файлы чата');
  container.innerHTML = `<p class="muted">Ассистент видит файлы этого чата. Загружайте только то, что хотите использовать в текущей переписке.</p>
    <form class="upload"><label>Выберите файл<input type="file" name="file" required></label><button type="submit" class="button primary">Загрузить</button><label class="git-confirm upload-replace"><input type="checkbox" name="replace"> Заменить файл с таким же именем</label></form>
    <p class="feedback" aria-live="polite"></p><ul class="file-list"></ul><div class="file-actions"><button class="link-button" id="refresh-files" type="button">Обновить список</button><button class="link-button" id="git-workspace" type="button">Git в этом чате</button></div>
    <details class="sandbox-actions"><summary>Дополнительно: запуск в песочнице</summary>
      <p class="muted">Запускается только код из поля ниже, в папке этого чата и без доступа к сети. Песочницу должен включить администратор.</p>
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
  sandboxForm.onsubmit = event => {
    event.preventDefault();
    const {tool,source} = Object.fromEntries(new FormData(sandboxForm));
    if (!source.trim()) return;
    lock(event.submitter, async () => {
      sandboxOut.hidden = true; sandboxOut.textContent = '';
      feedback(sandboxInfo,'Выполняем в песочнице…');
      try {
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
    for (const file of items.slice(0,4)) strip.append(downloadLink(id,file,'file-chip'));
    if (items.length > 4) strip.append(button('+'+(items.length-4)+' файл(ов)',files,'button quiet file-chip'));
    strip.hidden = !items.length;
  } catch { /* Files panel reports the storage error when open. */ }
}
function size(bytes) {
  if (!Number.isFinite(bytes)) return '';
  if (bytes < 1024) return bytes+' Б';
  if (bytes < 1024*1024) return (bytes/1024).toFixed(1)+' КБ';
  return (bytes/(1024*1024)).toFixed(1)+' МБ';
}

function settings() {
  const box = setSection('settings');
  box.innerHTML = `<h1>Настройки</h1><nav class="tabs" aria-label="Разделы настроек">
    <button class="tab" data-tab="providers" type="button">Провайдеры</button>
    <button class="tab" data-tab="memory" type="button">Память</button>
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
    else if (tabId === 'git') gitSettings(inner);
    else accountSettings(inner);
  }
  for (const tab of box.querySelectorAll('.tab')) tab.onclick = () => open(tab.dataset.tab);
  open('providers');
}
const providerTypes = {alibaba:'Alibaba Token Plan',deepseek:'DeepSeek',openrouter:'OpenRouter',custom:'Совместимый с OpenAI'};
function providerSettings(box,preset=null,note='') {
  box.innerHTML = `<h3>Провайдеры моделей</h3><div class="settings-list"></div>
    <h3 id="provider-editor-title"></h3>
    <form class="settings-form">
      <label>Название <input name="name" required maxlength="100" placeholder="Название провайдера"></label>
      <label>Провайдер <select name="kind"></select></label>
      <label id="base-row">Базовый URL <input name="base_url" type="url" autocomplete="off" placeholder="https://api.example.com/v1"></label>
      <label>Модель по умолчанию <input name="model" required maxlength="200" placeholder="Идентификатор модели у провайдера"></label>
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
  form.elements.base_url.value = preset?.base_url ?? '';
  q('#key-hint',box).textContent = preset?.has_key ? 'Ключ уже сохранён. Оставьте поле пустым, чтобы его не менять, или введите новый.' : 'Ключ хранится на сервере и после сохранения не отображается.';
  feedback(info,note);
  const updateBase = () => {
    const custom = form.elements.kind.value === 'custom';
    q('#base-row',box).hidden = !custom;
    form.elements.base_url.required = custom;
    form.elements.api_key.required = !preset?.has_key || (preset.kind !== form.elements.kind.value || (custom && form.elements.base_url.value.trim().replace(/\/+$/,'') !== String(preset.base_url ?? '').replace(/\/+$/,'')));
  };
  form.elements.kind.onchange = updateBase;
  form.elements.base_url.oninput = updateBase;
  updateBase();
  if (preset) q('.form-actions',box).append(button('Отменить редактирование',()=>providerSettings(box),'button quiet'));
  form.onsubmit = event => {
    event.preventDefault();
    let body = Object.fromEntries(new FormData(form));
    if (body.api_key === '') delete body.api_key;
    if (body.kind !== 'custom') delete body.base_url;
    if (body.base_url) {
      try {
        const url = new URL(body.base_url);
        if (url.protocol !== 'https:' || url.username || url.password || url.search || url.hash) throw new Error();
      } catch {
        feedback(info,'Укажите HTTPS-адрес API без логина, пароля, параметров и фрагмента.','error');
        return;
      }
    }
    lock(event.submitter, async () => {
      try {
        await api('/providers'+(preset ? '/'+encodeURIComponent(preset.id) : ''),{method:preset?'PUT':'POST',body});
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
    const remove = button('Удалить',()=>{
      if (!confirm('Удалить этого провайдера?')) return;
      lock(remove, async () => {
        try {
          await api('/providers/'+encodeURIComponent(provider.id),{method:'DELETE'});
          state.providers = state.providers.filter(x=>x.id !== provider.id);
          state.models.delete(String(provider.id));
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
    q('#git-config',box).textContent = config.enabled ? 'Доступны только репозитории, разрешённые администратором. Импорт и отправка изменений запускаются вручную.' : 'Администратор не включил интеграцию с GitHub.';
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
  if (!config.enabled || !config.has_key) {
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
      <p class="muted">Копирует подходящие файлы из корня публичного репозитория в пустой чат. Папки и история Git не копируются.</p>
      <form class="settings-form">
        <label>Разрешённый репозиторий <select name="repo" required></select></label>
        <label>Ветка <input name="branch" value="main" maxlength="200" required></label>
        <div><button class="button primary" type="submit">Импортировать файлы</button></div>
      </form>`;
    const form = q('form',wrapper);
    for (const repo of listedRepos(config)) form.elements.repo.add(new Option(repo,repo));
    if (!form.elements.repo.options.length) {
      form.hidden = true;
      wrapper.append(element('p','muted','Нет репозиториев, разрешённых для импорта.'));
    }
    form.onsubmit = event => {
      event.preventDefault();
      lock(event.submitter,async()=>{
        try {
          feedback(info,'Импортируем файлы…');
          const {repo,branch} = Object.fromEntries(new FormData(form));
          const result = await api(endpoint+'/import',{method:'POST',body:{repo,branch}});
          if (!live()) return;
          await Promise.all([refresh(),refreshFileStrip(id)]);
          if (live() && Number.isInteger(result?.imported)) {
            feedback(info,'Импортировано: '+result.imported+' · Пропущено: '+(result.skipped ?? 0)+'.');
          }
        } catch(e) { if (live()) feedback(info,errors(e),'error'); }
      });
    };
    statusArea.append(wrapper);
  }
  async function refresh(submitter) {
    return lock(submitter,async()=>{
      if (!live()) return;
      feedback(info,'Проверяем состояние рабочей папки…');
      statusArea.replaceChildren();
      try {
        const status = await api(endpoint+'/status');
        if (!live()) return;
        feedback(info);
        if (!status?.repo) importForm();
        else preview(status);
      } catch(e) {
        if (!live()) return;
        if (e.status === 404) {feedback(info); importForm();}
        else feedback(info,errors(e),'error');
      }
    });
  }
  function preview(status) {
    statusArea.replaceChildren();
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
          const result = await api(endpoint+'/push',{method:'POST',body:{
            expected_head:status.expected_head, preview_id:status.preview_id, message, confirm:true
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
  state.user = null; state.chats = []; state.providers = [];
  state.drafts.clear(); state.models.clear();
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
