import test from 'node:test';
import assert from 'node:assert/strict';
import {JSDOM} from 'jsdom';
import {build} from 'vite';
import {fileURLToPath} from 'node:url';

const workspace = fileURLToPath(new URL('../',import.meta.url));
const json = (body,status=200) => Response.json(body,{status});
const encoder = new TextEncoder();
let client;
const buildClient = () => client ??= compileClient();
const compileClient = async () => {
  const built = await build({root:workspace, configFile:false, logLevel:'silent', build:{write:false,minify:false}});
  return built.output.find(output=>output.type === 'chunk' && output.isEntry).code;
};

async function waitFor(fn) {
  for (let i=0; i<120; i++) {
    const value = fn();
    if (value) return value;
    await new Promise(resolve=>setTimeout(resolve,10));
  }
  throw new Error('Fixture condition timed out');
}

test('built workspace login, chat streaming, provider credentials, files and account controls', async () => {
  const code = await buildClient();
  const {window} = new JSDOM('<!doctype html><div id="app"></div>',{runScripts:'outside-only',pretendToBeVisual:true,url:'https://workspace.example'});
  const calls = [];
  let login = false;
  let created = false;
  let files = [];
  let model = 'fixture/model';
  let imported = false, pushed = false, configured = false;
  const link = {repo:'demo/repository',branch:'goloom/chat-fix/example',can_write:true,expected_head:'fixture-head',preview_id:'fixture-preview'};
  const chat = {id:'chat-fixture',title:'Example dialogue'};
  const provider = () => ({id:'fixture',kind:'deepseek',name:'Fixture provider',model,has_key:true});
  const fixture = async (path,options) => {
    const method = options.method;
    calls.push({path,method,body:options.body});
    if (method !== 'GET') assert.equal(options.headers['X-GoLoom'],'1');
    assert.equal(options.credentials,'same-origin');
    if (path === '/api/me') return login ? json({id:'owner',email:'me@example.test'}) : json({error:'Not signed in'},401);
    if (path === '/api/auth/login') {
      login = true;
      return json({id:'owner',email:'me@example.test'});
    }
    if (path === '/api/auth/logout') {
      login = false;
      return new Response(null,{status:204});
    }
    if (path === '/api/providers') return json([provider()]);
    if (path === '/api/providers/fixture' && method === 'PUT') {
      const changes = JSON.parse(options.body);
      assert.equal(changes.api_key,undefined);
      model = changes.model;
      return json(provider());
    }
    if (path === '/api/chats') {
      if (method === 'POST') { created = true; return json(chat,201); }
      return json(created ? [chat] : []);
    }
    if (path === '/api/chats/chat-fixture/messages' && method === 'GET') return json([]);
    if (path === '/api/chats/chat-fixture/runs' && method === 'POST') {
      assert.deepEqual(JSON.parse(options.body),{content:'Example dialogue',provider_id:'fixture',model:'fixture/model'});
      return json({id:'r1',chat_id:chat.id,status:'running',model},202);
    }
    if(path==='/api/chats/chat-fixture/runs/r1/events?after=0'){
      files = [{name:'summary.md',size:23}];
      return json({run:{id:'r1',status:'done'},events:[{seq:1,name:'status',data:{name:'provider',state:'running'}},{seq:2,name:'delta',data:{content:'**Reply** with $x^2$'}},{seq:3,name:'done',data:{}}]});
    }
    if (path === '/api/git/settings') {
      if (method === 'PUT') {
        assert.deepEqual(JSON.parse(options.body),{author_name:'Updated author',author_email:'me@example.test'});
        configured = true;
      }
      return json({enabled:true,has_key:true,author_name:configured?'Updated author':'Fixture author',author_email:'me@example.test',allowed_repos:[link.repo]});
    }
    const git = '/api/chats/chat-fixture/git';
    if (path === git+'/status') {
      return imported ? json({...link,changes:pushed?[]:[{name:'summary.md',status:'modified'}]}) : json({error:'No imported repository'},404);
    }
    if (path === git+'/import' && method === 'POST') {
      assert.deepEqual(JSON.parse(options.body),{repo:link.repo,branch:'main'});
      imported = true;
      return json({},201);
    }
    if (path === git+'/diff?name=summary.md') return json({diff:'+ Example result'});
    if (path === git+'/workflow' && method === 'GET') return json({...link,base:'main',sha:link.expected_head,mode:'manual',feature_branch:link.branch,branch_prefix:'goloom/chat-fix/',has_key:true,enabled:true});
    if (path === git+'/workflow' && method === 'POST') {
      assert.deepEqual(JSON.parse(options.body),{action:'push',expected_head:'fixture-head',preview_id:'fixture-preview',message:'Example commit',confirm:true});
      pushed = true;
      return json({commit:'fixture-commit'});
    }
    if (path === '/api/chats/chat-fixture/files' && method === 'GET') return json(files);
    throw new Error('Unhandled fixture request '+method+' '+path);
  };
  window.fetch = fixture;
  let confirmPush = false;
  window.confirm = () => confirmPush;
  window.TextDecoder = TextDecoder;
  window.TextEncoder = TextEncoder;
  window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  window.HTMLDialogElement.prototype.close = function () { this.open = false; this.dispatchEvent(new window.Event('close')); };
  const q = sel => window.document.querySelector(sel);
  try {
    window.eval(code);
    const form = await waitFor(()=>q('.auth-form form'));
    form.elements.email.value='me@example.test';
    form.elements.password.value='test-fixture';
    form.requestSubmit();
    await waitFor(()=>q('#provider')?.value==='fixture');
    const prompt = q('#prompt');
    prompt.value='Example dialogue';
    prompt.dispatchEvent(new window.Event('input'));
    q('.composer').requestSubmit();
    await waitFor(()=>q('.assistant strong')?.textContent === 'Reply');
    assert.ok(q('.assistant .katex math'));
    assert.equal(q('#title').textContent,'Example dialogue');
    assert.equal(q('.user .message-body').textContent,'Example dialogue');
    assert.equal(q('#prompt').value,'');
    assert.equal(q('#stop').hidden,true);
    const file = await waitFor(()=>q('#file-strip a'));
    assert.equal(file.getAttribute('href'),'/api/chats/chat-fixture/files/summary.md');
    assert.equal(file.download,'summary.md');
    q('#files').click();
    await waitFor(()=>q('.file-list a'));
    q('#git-workspace').click();
    const importForm = await waitFor(()=>q('select[name=repo]')?.form);
    importForm.requestSubmit();
    const diff = await waitFor(()=>q('button[aria-label="Показать изменения файла summary.md"]'));
    diff.click();
    await waitFor(()=>q('.git-diff pre')?.textContent === '+ Example result');
    const pushForm = q('.git-push');
    pushForm.elements.message.value = 'Example commit';
    assert.equal(pushForm.checkValidity(),false);
    pushForm.elements.confirm.checked = true;
    pushForm.requestSubmit();
    assert.equal(pushed,false);
    confirmPush = true;
    pushForm.requestSubmit();
    await waitFor(()=>q('.git-panel .feedback')?.textContent === 'Отправлен коммит fixture-commit.');
    assert.equal(pushed,true);
    q('#git-account').click();
    const gitForm = await waitFor(()=>q('input[name=author_name]')?.form);
    assert.equal(gitForm.elements.api_key.value,'');
    gitForm.elements.author_name.value='Updated author';
    gitForm.requestSubmit();
    await waitFor(()=>configured);
    q('#dialog-close').click();
    q('#settings').click();
    (await waitFor(()=>q('.settings-item button'))).click();
    const settings = q('.settings-form');
    assert.equal(settings.elements.api_key.value,'');
    settings.elements.model.value='fixture/edited-model';
    settings.requestSubmit();
    await waitFor(()=>q('.settings-item small')?.textContent.includes('fixture/edited-model'));
    q('[data-tab=account]').click();
    q('.settings-panel button').click();
    await waitFor(()=>q('.auth-form form'));
    assert.ok(calls.some(call=>call.path === '/api/auth/logout'));
    assert.equal(window.localStorage.length,0);
    assert.equal(window.sessionStorage.length,0);
  } finally { if (typeof window.close === 'function') window.close(); }
});

function browserFixture(fetch,url='https://workspace.example') {
  const {window}=new JSDOM('<!doctype html><div id="app"></div>',{runScripts:'outside-only',pretendToBeVisual:true,url});
  window.fetch=fetch;
  window.confirm=()=>true;
  window.TextDecoder=TextDecoder;
  window.TextEncoder=TextEncoder;
  return {window,q:s=>window.document.querySelector(s),all:s=>Array.from(window.document.querySelectorAll(s))};
}
const fakeVersion = {version:'0.2.0',commit:'1234567890abcdef'};
const users = [
  {id:'owner',email:'owner@example.test',role:'owner',blocked:false},
  {id:'admin',email:'admin@example.test',role:'admin',blocked:false},
  {id:'member',email:'member@example.test',role:'user',blocked:false},
];

test('invite fragment opens Russian registration, clears URL, and expires the session on auth failure', async () => {
  const code=await buildClient();
  let registered=false;
  const {window,q}=browserFixture(async(path,options)=>{
    if (path==='/api/version') return json(fakeVersion);
    if (path==='/api/me') return json({error:'Sign in required'},401);
    if (path==='/api/auth/register') {
      assert.deepEqual(JSON.parse(options.body),{email:'member@example.test',password:'test-fixture-pass',invite_code:'test-secret'});
      registered=true; return json(users[2],201);
    }
    if (path==='/api/chats') return json([]);
    if (path==='/api/providers') return json([{id:'shared-model',name:'Общая модель',model:'fixture/locked',shared:true}]);
    if (path==='/api/settings') return json({error:'Sign in required'},401);
    if (path==='/api/memory') return json([]);
    throw new Error('Unexpected fixture request '+path);
  },'https://workspace.example/#invite=test-secret');
  try {
    window.eval(code);
    const form=await waitFor(()=>q('.auth-form form'));
    assert.equal(form.elements.invite_code.value,'test-secret');
    assert.equal(window.location.hash,'');
    form.elements.email.value='member@example.test';
    form.elements.password.value='test-fixture-pass';
    form.requestSubmit();
    await waitFor(()=>q('#provider')?.value==='shared-model');
    assert.equal(registered,true);
    assert.equal(q('#model').readOnly,true);
    assert.equal(q('#model').value,'fixture/locked');
    assert.equal(q('[data-section=admin]'),null);
    assert.equal(q('.version-label').textContent,'0.2.0 · 1234567890');
    q('#settings').click();
    assert.equal(q('.workspace').dataset.section,'settings');
    assert.equal(q('.settings-item button'),null);
    q('[data-tab=memory]').click();
    await waitFor(()=>q('.auth-form h2')?.textContent==='Вход в GoLoom');
    assert.match(q('.auth-form .feedback').textContent,/Сеанс завершён/);
  } finally { if (typeof window.close==='function') window.close(); }
});

test('owner can administer users, one-time invites, model grants and updater', async()=>{
  const code=await buildClient();
  const requests=[];
  const now=new Date().toISOString();
  const expires=new Date(Date.now()+3600000).toISOString();
  let invitation,grant;
  let update={enabled:true,current_commit:'old',remote_commit:'new',update_available:true,state:'idle',log:'<script>not executable</script>',updated_at:now};
  const {window,q,all}=browserFixture(async(path,options)=>{
    const verb=options.method;
    const body=options.body ? JSON.parse(options.body) : undefined;
    requests.push({path,verb,body});
    if (path==='/api/version') return json(fakeVersion);
    if (path==='/api/me') return json(users[0]);
    if (path==='/api/chats') return json([]);
    if (path==='/api/providers') return json([
      {id:'model1',name:'Shared allowed',model:'test',kind:'deepseek',shareable:true},
      {id:'model2',name:'Alibaba',model:'test',kind:'alibaba'},
      {id:'model3',name:'Shared to owner',model:'test',shared:true},
    ]);
    if (path==='/api/admin/users') return json(users);
    if (path==='/api/admin/users/member' && verb==='PATCH') return json({...users[2],...body});
    if (path==='/api/admin/users/member/reset-sessions') return new Response(null,{status:204});
    if (path==='/api/admin/invites' && verb==='POST') {
      invitation={id:'invite',role:body.role,expires_at:expires,created_at:now};
      return json({...invitation,code:'once-fixture'},201);
    }
    if (path==='/api/admin/invites/invite' && verb==='DELETE') {
      invitation.revoked_at=now;
      return new Response(null,{status:204});
    }
    if (path==='/api/admin/invites') return json(invitation?[invitation]:[]);
    if (path==='/api/admin/grants' && verb==='POST') {
      grant={id:'grant',provider_name:'Shared allowed',user_email:users[2].email,expires_at:expires};
      return json(grant,201);
    }
    if (path==='/api/admin/grants/grant' && verb==='DELETE') {
      grant.revoked_at=now;
      return new Response(null,{status:204});
    }
    if (path==='/api/admin/grants') return json(grant?[grant]:[]);
    if (path==='/api/admin/update') return json(update);
    if (path==='/api/admin/update/check') {update={...update,state:'idle'}; return json(update,202);}
    if (path==='/api/admin/update/apply') {update={...update,state:'updated',update_available:false}; return json(update,202);}
    throw new Error('Unexpected fixture request '+verb+' '+path);
  });
  const clickLabel=text=>all('#section-page button').find(button=>button.textContent===text).click();
  try {
    window.eval(code);
    (await waitFor(()=>q('[data-section=admin]'))).click();
    await waitFor(()=>all('.admin-card').length===3);
    const member=all('.admin-card').find(card=>card.textContent.includes(users[2].email));
    [...member.querySelectorAll('button')].find(button=>button.textContent==='Сбросить сеансы').click();
    await waitFor(()=>requests.some(r=>r.path==='/api/admin/users/member/reset-sessions' && r.verb==='POST'));
    await waitFor(()=>q('.admin-pane .feedback')?.textContent==='Сеансы завершены.');
    [...member.querySelectorAll('button')].find(button=>button.textContent==='Заблокировать').click();
    await waitFor(()=>requests.some(r=>r.path==='/api/admin/users/member' && r.body?.blocked===true));
    await waitFor(()=>q('.admin-pane .feedback')?.textContent==='Пользователь заблокирован.');
    q('[data-admin-tab=invites]').click();
    q('.admin-form').requestSubmit();
    const revealed=await waitFor(()=>q('input[aria-label="Ссылка для регистрации"]'));
    assert.equal(revealed.value,'https://workspace.example/#invite=once-fixture');
    await waitFor(()=>q('.admin-card button'));
    clickLabel('Отозвать');
    await waitFor(()=>invitation?.revoked_at);
    q('[data-admin-tab=grants]').click();
    await waitFor(()=>q('.admin-form select[name=provider]')?.options.length);
    assert.deepEqual(Array.from(q('.admin-form select[name=provider]').options,v=>v.value),['model1']);
    q('.admin-form select[name=user]').value='member';
    q('.admin-form').requestSubmit();
    await waitFor(()=>requests.some(r=>r.path==='/api/admin/grants' && r.body?.user_id==='member'));
    await waitFor(()=>q('.admin-card button'));
    clickLabel('Отозвать');
    await waitFor(()=>grant?.revoked_at);
    q('[data-admin-tab=update]').click();
    await waitFor(()=>q('.update-card dd'));
    assert.equal(q('.admin-pane pre script'),null);
    clickLabel('Проверить обновления');
    await waitFor(()=>requests.some(r=>r.path==='/api/admin/update/check'));
    await waitFor(()=>all('#section-page button').some(b=>b.textContent==='Проверить обновления'&&!b.disabled));
    clickLabel('Обновить сейчас');
    await waitFor(()=>requests.some(r=>r.path==='/api/admin/update/apply'));
  } finally { if (typeof window.close==='function') window.close(); }
});

test('administrator cannot manage owner/admin accounts, grant models, or apply updates', async()=>{
  const code=await buildClient();
  const {window,q,all}=browserFixture(async(path)=>{
    if (path==='/api/version') return json(fakeVersion);
    if (path==='/api/me') return json(users[1]);
    if (path==='/api/chats' || path==='/api/providers') return json([]);
    if (path==='/api/admin/users') return json(users);
    if (path==='/api/admin/invites') return json([]);
    if (path==='/api/admin/update') return json({enabled:true,state:'idle',update_available:true});
    throw new Error('Unexpected fixture request '+path);
  });
  try {
    window.eval(code);
    (await waitFor(()=>q('[data-section=admin]'))).click();
    await waitFor(()=>all('.admin-card').length===3);
    const cards=all('.admin-card');
    assert.equal(cards[0].querySelectorAll('button').length,0);
    assert.equal(cards[1].querySelectorAll('button').length,0);
    assert.equal(cards[2].querySelectorAll('button').length,2);
    assert.equal(q('[data-admin-tab=grants]'),null);
    q('[data-admin-tab=invites]').click();
    assert.equal(q('select[name=role]').options.length,1);
    q('[data-admin-tab=update]').click();
    await waitFor(()=>q('.update-card dd'));
    assert.equal(all('.admin-pane button').some(b=>b.textContent==='Обновить сейчас'),false);
  } finally { if (typeof window.close==='function') window.close(); }
});

test('chat deep links and browser history, draft persistence on file paste, and delete', async()=>{
  const requests=[];
  const chat={id:'old',title:'Сохранённый чат'};
  const draft={id:'new',title:'Новый чат'};
  const {window,q}=browserFixture(async(path,opt)=>{
    requests.push({path,method:opt.method,body:opt.body});
    if (path==='/api/version') return json(fakeVersion);
    if (path==='/api/me') return json(users[0]);
    if (path==='/api/providers') return json([]);
    if (path==='/api/chats' && opt.method==='POST') return json(draft,201);
    if (path==='/api/chats') return json([chat]);
    if (path==='/api/chats/old/messages') return json([{role:'assistant',content:'**История**',
      files:[{name:'report.md',size:1024}]}]);
    if (path==='/api/chats/old/files') return json([]);
    if (path==='/api/chats/new/files' && opt.method==='POST') return json({name:'cover.png',size:3},201);
    if (path==='/api/chats/new/files') return json([{name:'cover.png',size:3}]);
    if (path==='/api/chats/new' && opt.method==='DELETE') return new Response(null,{status:204});
    throw new Error('Unexpected fixture request '+path);
  },'https://workspace.example/chat/old');
  try {
    window.eval(await buildClient());
    await waitFor(()=>q('.assistant strong')?.textContent==='История');
    assert.equal(q('.message .file-card').download,'report.md');
    q('.section-nav [data-section=settings]').click();
    assert.equal(window.location.pathname,'/settings');
    window.history.back();
    await waitFor(()=>q('.workspace')?.dataset.section==='chat'&&window.location.pathname==='/chat/old');
    await waitFor(()=>q('.assistant strong')?.textContent==='История');
    q('#new').click();
    assert.equal(window.location.pathname,'/');
    assert.equal(requests.filter(x=>x.path==='/api/chats'&&x.method==='POST').length,0);
    const paste=new window.Event('paste',{bubbles:true,cancelable:true});
    Object.defineProperty(paste,'clipboardData',{value:{files:[new window.File(['abc'],'cover.png',{type:'image/png'})],getData:()=>''}});
    q('#prompt').dispatchEvent(paste);
    await waitFor(()=>q('#composer-files a')?.download==='cover.png');
    assert.equal(window.location.pathname,'/chat/new');
    assert.deepEqual(requests.filter(x=>x.path==='/api/chats/new/files'&&x.method==='POST').map(x=>x.body.get('file').name),['cover.png']);
    q('[aria-label="Удалить чат: Новый чат"]').click();
    await waitFor(()=>window.location.pathname==='/');
    assert.equal(q('[aria-label="Удалить чат: Новый чат"]'),null);
  } finally { if (typeof window.close==='function') window.close(); }
});

test('streamed sandbox code stays inert and requires one explicit chat-scoped decision', async()=>{
  let modelStream;
  const calls=[];
  const {window,q}=browserFixture(async(path,opt)=>{
    calls.push({path,method:opt.method});
    if (path==='/api/version') return json(fakeVersion);
    if (path==='/api/me') return json(users[2]);
    if (path==='/api/providers') return json([{id:'fixture',kind:'deepseek',name:'Demo',model:'fixture/model'}]);
    if (path==='/api/chats') return json([{id:'active',title:'Песочница'}]);
    if (path==='/api/chats/active/files') return json([]);
    if (path==='/api/chats/active/messages' && opt.method==='GET') return json([]);
    if(path==='/api/chats/active/runs' && opt.method==='POST')return json({id:'r1',chat_id:'active',status:'running'},202);
    if(path==='/api/chats/active/runs/r1/events?after=0')return json({run:{id:'r1',status:'running'},events:[{seq:1,name:'sandbox_approval',data:{id:'approval',tool:'python_exec',source:'print("<img>")',expires_in_seconds:5}}]});
    if(path==='/api/chats/active/runs/r1/events?after=1')return json({run:{id:'r1',status:modelStream?'done':'running'},events:modelStream?[{seq:2,name:'sandbox_result',data:{id:'approval',state:'completed',stdout:'<img>',exit_code:0,files:[{name:'result.txt',size:5}]}},{seq:3,name:'sandbox_auto',data:{id:'next',tool:'bash_exec',source:'echo "<img>"',network:'artifacts',artifacts:['fixture']}},{seq:4,name:'sandbox_result',data:{id:'next',state:'completed',stdout:'<img>',exit_code:0}},{seq:5,name:'done',data:{}}]:[]});
    if(path==='/api/chats/active/sandbox-approval/approval'){
      assert.deepEqual(JSON.parse(opt.body),{approve:true});modelStream=true;
      return new Response(null,{status:204});
    }
    throw new Error('Unexpected fixture request '+path);
  },'https://workspace.example/chat/active');
  try {
    window.eval(await buildClient());
    await waitFor(()=>q('#send')&&!q('#send').disabled);
    const prompt=q('#prompt');
    prompt.value='Проверь печать';
    q('.composer').requestSubmit();
    const card=await waitFor(()=>q('.approval-card'));
    assert.equal(card.querySelector('pre').textContent,'print("<img>")');
    assert.equal(card.querySelector('img'),null);
    assert.equal(calls.filter(x=>x.path.includes('/sandbox-approval/')).length,0);
    card.querySelector('button').click();
    await waitFor(()=>q('.message .file-card')?.download==='result.txt');
    assert.equal(calls.filter(x=>x.path.includes('/sandbox-approval/')).length,1);
    assert.deepEqual(Array.from(q('.sandbox-result').querySelectorAll('pre'),pre=>pre.textContent),['print("<img>")','<img>']);
    assert.equal(q('.sandbox-result img'),null);
    const auto=Array.from(window.document.querySelectorAll('.sandbox-result')).find(el=>el.querySelector('summary').textContent==='Автозапуск · Bash');
    assert.match(auto.textContent,/fixture/);assert.equal(auto.querySelector('pre').textContent,'echo "<img>"');assert.equal(auto.querySelector('img,button'),null);
  } finally { if (typeof window.close==='function') window.close(); }
});

test('Pulse Relay setup, opt-in delegation, worker events and direct chat', async()=>{
  let refills=0;
  const models=[{id:'ds',kind:'deepseek',name:'DeepSeek',model:'coordinator'}];
  const requests=[];
  const {window,q,all}=browserFixture(async(path,opt)=>{
    if (path==='/api/version') return json(fakeVersion);
    if (path==='/api/me') return json(users[2]);
    if (path==='/api/chats') return json([{id:'active',title:'Team'}]);
    if (path==='/api/providers' && opt.method==='POST') {
      const provider=JSON.parse(opt.body);
      assert.equal(provider.api_key,'test-key');
      assert.equal(provider.base_url,'https://relay.example:8443');
      assert.equal(provider.kind,'pulse_relay');
      delete provider.api_key;
      models.push({...provider,id:'relay',has_key:true});
      return json(models[1],201);
    }
    if (path==='/api/providers') return json(models);
    if (path==='/api/providers/relay/pulse/replenish') {
      assert.equal(opt.method,'POST');
      assert.deepEqual(JSON.parse(opt.body),{confirm:true});
      refills++;
      return json({requested:1});
    }
    if (path==='/api/providers/relay/pulse') return json({models:['gpt-6.2-sol-max'],subscriptions:1,warm:2,active_sessions:1});
    if (path==='/api/chats/active/files') return json([]);
    if (path==='/api/chats/active/messages') return json([]);
    if (path==='/api/chats/active/runs' && opt.method==='POST'){
      requests.push(JSON.parse(opt.body));return json({id:'r'+requests.length,chat_id:'active',model:'test',status:'running'},202);
    }
    if(/^\/api\/chats\/active\/runs\/r[12]\/events/.test(path)){
      const events=[
        ['pulse',{id:'a',agent:'audit',state:'running',model:'test'}],['pulse',{id:'a',agent:'audit',state:'done',model:'test'}],['delta',{content:'Answer'}],['done',{}],
      ];return json({run:{id:'r'+requests.length,status:'done'},events:events.map(([name,data],i)=>({seq:i+1,name,data}))});
    }
    throw new Error('Unexpected request '+path);
  },'https://workspace.example/chat/active');
  try {
    window.eval(await buildClient());
    await waitFor(()=>q('#send')&&!q('#send').disabled);
    assert.ok(q('#pulse-row').hidden);
    q('#settings').click();
    const form=await waitFor(()=>q('.settings-form'));
    const choose=(field,value)=>{field.value=value;field.dispatchEvent(new window.Event('change'));};
    choose(form.elements.kind,'pulse_relay');
    assert.equal(form.elements.model.value,'gpt-6.2-astra-ultra');
    form.elements.base_url.value='http://relay.example:8181';
    form.elements.base_url.dispatchEvent(new window.Event('input'));
    assert.match(q('#base-hint').textContent,/без шифрования/);
    form.elements.base_url.value='https://relay.example:8443';
    form.elements.api_key.value='test-key';
    form.requestSubmit();
    const check=await waitFor(()=>all('.settings-item button').find(b=>b.textContent==='Проверить Pulse'));
    check.click();
    await waitFor(()=>q('.settings-item [role=status]')?.textContent.includes('Свободно — 2'));
    const refill=all('.settings-item button').find(b=>b.textContent==='Пополнить пул');
    window.confirm=()=>false;
    refill.click();
    assert.equal(refills,0);
    window.confirm=()=>true;
    refill.click();
    await waitFor(()=>q('.settings-item [role=status]')?.textContent.includes('Запрошено исполнителей — 1'));
    assert.equal(refills,1);
    assert.ok(q('#pulse-models option[value="gpt-6.2-sol-max"]'));
    window.history.back();
    await waitFor(()=>window.location.pathname==='/chat/active'&&!q('#send').disabled);
    assert.equal(q('#pulse-provider').value,'');
    choose(q('#pulse-provider'),'relay');
    q('#pulse-model').value='gpt-6.2-sol-max';
    q('#prompt').value='Review';
    q('.composer').requestSubmit();
    await waitFor(()=>q('.pulse-progress [data-state=done]'));
    assert.equal(all('.pulse-progress span').length,1);
    assert.deepEqual(requests[0],{content:'Review',provider_id:'ds',model:'coordinator',pulse_provider_id:'relay',pulse_model:'gpt-6.2-sol-max'});
    choose(q('#provider'),'relay');
    assert.ok(q('#pulse-row').hidden);
    q('#prompt').value='Direct';
    q('.composer').requestSubmit();
    await waitFor(()=>requests.length===2);
    assert.deepEqual(requests[1],{content:'Direct',provider_id:'relay',model:'gpt-6.2-astra-ultra'});
  } finally {if (typeof window.close==='function') window.close();}
});


test('PNG can be detached, sent once and reopened mid-run; a new tab only reads the journal',async()=>{
  const files=[], messages=[], requests=[];let current=null,finished=false;
  const png=Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Wl6AvsAAAAASUVORK5CYII=','base64');
  const fixture=async(path,opt)=>{
    if(path==='/api/version')return json(fakeVersion);
    if(path==='/api/me')return json(users[0]);
    if(path==='/api/providers')return json([{id:'relay',kind:'pulse_relay',name:'Pulse',model:'fixture/vision'}]);
    if(path==='/api/providers/relay/models')return json({models:['fixture/vision','fixture/code']});
    if(path==='/api/chats')return json([{id:'cat',title:'Картинка',last_run:current}]);
    if(path==='/api/chats/cat/files'&&opt.method==='POST'){let f=opt.body.get('file'),entry={name:f.name,size:f.size};files.push(entry);return json(entry,201);}
    if(path==='/api/chats/cat/files')return json(files);
    if(path==='/api/chats/cat/messages')return json(messages);
    if(path==='/api/chats/cat/runs/latest')return json(current);
    if(path==='/api/chats/cat/runs'&&opt.method==='POST'){
      const body=JSON.parse(opt.body);requests.push(body);
      messages.push({role:'user',content:body.content,files:files.filter(f=>body.attachments.includes(f.name))});
      current={id:'r42',chat_id:'cat',model:body.model,status:'running'};return json(current,202);}
    if(path.startsWith('/api/chats/cat/runs/r42/events?after=')){
      const seq=Number(path.split('=').pop());const events=[{seq:1,name:'delta',data:{content:'Красный'}},...(finished?[{seq:2,name:'delta',data:{content:' квадрат'}},{seq:3,name:'done',data:{}}]:[])];
      return json({run:{...current,status:finished?'done':'running'},events:events.filter(e=>e.seq>seq)});}
    throw Error('Unhandled fixture '+path);
  };
  const b=browserFixture(fixture,'https://workspace.example/chat/cat');let second;
  const paste=(w,q,name)=>{const event=new w.Event('paste',{bubbles:true});Object.defineProperty(event,'clipboardData',{value:{files:[new w.File([png],name,{type:'image/png'})],getData:()=>''}});q('#prompt').dispatchEvent(event);};
  try{
    b.window.eval(await buildClient());await waitFor(()=>b.q('#send')&&!b.q('#send').disabled);
    await waitFor(()=>b.q('#provider-models option[value="fixture/code"]'));
    paste(b.window,b.q,'exclude.png');await waitFor(()=>b.q('[aria-label="Открепить exclude.png"]')&&!b.q('#send').disabled);
    b.q('[aria-label="Открепить exclude.png"]').click();assert.ok(b.q('#composer-files').hidden);
    paste(b.window,b.q,'tiny.png');await waitFor(()=>b.q('[aria-label="Открепить tiny.png"]')&&!b.q('#send').disabled);
    b.q('#prompt').value='Что видно?';b.q('.composer').requestSubmit();
    assert.ok(b.q('#composer-files').hidden);
    await waitFor(()=>b.q('.assistant .message-body')?.textContent.trim()==='Красный');
    assert.deepEqual(requests[0].attachments,['tiny.png']);
    assert.equal(b.q('.user img').getAttribute('src'),'/api/chats/cat/preview/tiny.png');
    b.window.dispatchEvent(new b.window.Event('pagehide'));if(typeof b.window.close==='function')b.window.close();
    second=browserFixture(fixture,'https://workspace.example/chat/cat');second.window.eval(await buildClient());
    await waitFor(()=>second.q('.assistant .message-body')?.textContent.trim()==='Красный');
    assert.equal(second.q('.user img').getAttribute('src'),'/api/chats/cat/preview/tiny.png');assert.ok(second.q('#composer-files').hidden);
    finished=true;await waitFor(()=>second.q('.assistant .message-body')?.textContent.trim()==='Красный квадрат');
    assert.equal(requests.length,1);assert.equal(second.q('.run-badge').dataset.status,'done');
  }finally{if(typeof b.window.close==='function')b.window.close();if(typeof second?.window.close==='function')second.window.close();}
});

test('two chats keep independent model and delegate choices across delayed writes, history, reload and a blank draft',async()=>{
  const models=[{id:'p',kind:'custom',name:'P',model:'default'},{id:'r',kind:'pulse_relay',name:'R',model:'worker'},{id:'g',kind:'custom',name:'Grant',model:'owner-only',shared:true}];
  const chats=[{id:'a',title:'Alpha'},{id:'b',title:'Beta'}];let hold,started=false,newBody;
  const fixture=async(path,opt)=>{
    if(path==='/api/version')return json(fakeVersion);
    if(path==='/api/me')return json(users[0]);
    if(path==='/api/providers')return json(models);
    if(path.includes('/models'))return json({models:[]});
    if(path==='/api/chats'&&opt.method==='POST'){newBody=JSON.parse(opt.body);const c={...newBody,id:'c'};chats.push(c);return json(c,201);}
    if(path==='/api/chats')return json(chats);
    const [,id,kind]=path.match(/^\/api\/chats\/(\w+)\/(.*)$/)||[];
    if(kind==='preferences'){
      const prefs=JSON.parse(opt.body);
      if(id==='a'&&!started){started=true;await new Promise(r=>hold=r);}
      chats.find(c=>c.id===id).preferences=prefs;
      return new Response(null,{status:204});
    }
    if(kind==='messages'||kind==='files')return json([]);
    if(kind==='runs/latest')return json(null);
    if(kind==='runs')return json({id:'run',model:'draft-model',status:'done'},202);
    if(kind?.startsWith('runs/run/events'))return json({run:{id:'run',status:'done'},events:[]});
    throw Error('unhandled '+path);
  };
  const page=async id=>{const b=browserFixture(fixture,'https://workspace.example/chat/'+id);b.window.eval(await buildClient());await waitFor(()=>b.q('#send')&&!b.q('#send').disabled);return b;};
  const b=await page('a');let second;
  const change=(el,v,ev='change')=>{el.value=v;el.dispatchEvent(new b.window.Event(ev,{bubbles:true}));};
  const open=async(title)=>{b.all('.chat-button').find(x=>x.textContent.includes(title)).click();await waitFor(()=>!b.q('#send').disabled);};
  try{
    change(b.q('#model'),'alpha/model','input');change(b.q('#pulse-provider'),'r');change(b.q('#pulse-model'),'alpha/helper','input');
    await open('Beta');
    assert.equal(b.q('#model').value,'default','unconfigured Beta must never inherit Alpha');
    assert.equal(b.q('#pulse-provider').value,'');
    change(b.q('#provider'),'g');assert.equal(b.q('#model').readOnly,true);
    await waitFor(()=>chats[1].preferences?.provider_id==='g');
    assert.equal(chats[1].preferences.model||'','');
    await open('Alpha');assert.equal(b.q('#model').value,'alpha/model');assert.equal(b.q('#pulse-model').value,'alpha/helper');
    await waitFor(()=>hold);hold();await waitFor(()=>chats[0].preferences?.pulse_model==='alpha/helper');
    second=await page('a');assert.equal(second.q('#model').value,'alpha/model');assert.equal(second.q('#pulse-provider').value,'r');
    assert.equal(second.q('#pulse-model').value,'alpha/helper');
    b.q('#new').click();assert.equal(b.q('#model').value,'default');assert.equal(b.q('#pulse-provider').value,'');
    change(b.q('#model'),'draft-model','input');assert.equal(chats.length,2);
    b.q('#prompt').value='send new';b.q('.composer').requestSubmit();
    await waitFor(()=>newBody);assert.equal(newBody.preferences.model,'draft-model');
  }finally{hold?.();if(typeof second?.window.close==="function")second.window.close();if(typeof b.window.close==="function")b.window.close();}
});

test('resetting the current Pulse worker asks for confirmation without clearing conversation, files or preferences',async()=>{
  let resets=0,confirm=false;
  const {window,q}=browserFixture(async(path,opt)=>{
    if(path==='/api/version')return json(fakeVersion);
    if(path==='/api/me')return json(users[2]); // ordinary chat owner, not server admin
    if(path==='/api/providers')return json([{id:'r',kind:'pulse_relay',name:'Pulse',model:'base'}]);
    if(path==='/api/providers/r/models')return json({models:['chosen']});
    if(path==='/api/chats')return json([{id:'a',title:'A',preferences:{provider_id:'r',model:'chosen'}}]);
    if(path==='/api/chats/a/files')return json([{name:'fixture.txt',size:5}]);
    if(path==='/api/chats/a/messages')return json([{role:'user',content:'keep me'}]);
    if(path==='/api/chats/a/runs/latest')return json(null);
    if(path==='/api/chats/a/pulse/reset'){
      assert.equal(opt.method,'POST');assert.deepEqual(JSON.parse(opt.body),{confirm:true});resets++;
      return new Response(null,{status:204});
    }
    throw Error('unhandled '+path);
  },'https://workspace.example/chat/a');
  try{
    window.confirm=()=>confirm;window.eval(await buildClient());
    await waitFor(()=>q('#pulse-reset')&&!q('#pulse-reset').hidden&&!q('#pulse-reset').disabled&&q('.message-body'));
    q('#pulse-reset').click();assert.equal(resets,0);
    confirm=true;q('#pulse-reset').click();
    await waitFor(()=>q('#status').textContent.includes('сброшена'));assert.equal(resets,1);
    assert.equal(q('#model').value,'chosen');assert.equal(q('.message-body').textContent,'keep me');
    assert.equal(q('#file-strip a').download,'fixture.txt');
    q('#new').click();assert.ok(q('#pulse-reset').hidden);
  }finally{if(typeof window.close==='function')window.close();}
});

test('public GitHub snapshots can be opened without a token or a write allowlist',async()=>{
  let linked=false,pushes=0;
  const repo='example/public-toolkit', git='/api/chats/demo/git';
  const user={id:'viewer',email:'viewer@example.test',role:'user'};
  const {window,q}=browserFixture(async(path,opt={})=>{
    if(path==='/api/version')return json(fakeVersion);
    if(path==='/api/me')return json(user);
    if(path==='/api/chats')return json([{id:'demo',title:'Demo'}]);
    if(path==='/api/providers')return json([]);
    if(path==='/api/chats/demo/runs/latest')return json(null);
    if(path==='/api/chats/demo/messages')return json([]);
    if(path==='/api/chats/demo/files')return json([{name:'screenshot.png',size:256}]);
    if(path==='/api/git/settings')return json({enabled:true,public_read:true,allowed_repos:[],has_key:false});
    if(path===git+'/status')return linked?json({repo,branch:'main',expected_head:'b'.repeat(40),preview_id:'a'.repeat(64),can_write:false,changes:[{name:'src/demo.go',status:'modified'}]}):json({error:'not imported'},404);
    if(path===git+'/import'){
      assert.deepEqual(JSON.parse(opt.body),{repo,branch:'main'});linked=true;
      return json({available:1,imported:0,skipped:0},201);
    }
    if(path===git+'/push'){pushes++;return json({error:'unexpected push'},500);}
    throw Error('Unexpected public repository fixture request: '+path);
  },'https://workspace.example/chat/demo');
  window.HTMLDialogElement.prototype.showModal=function(){this.open=true;};
  window.HTMLDialogElement.prototype.close=function(){this.open=false;this.dispatchEvent(new window.Event('close'));};
  try{
    window.eval(await buildClient());
    (await waitFor(()=>q('#files')&&!q('#files').disabled?q('#files'):null)).click();
    (await waitFor(()=>q('#git-workspace'))).click();
    const importHint=await waitFor(()=>q('.git-panel form')&&q('.git-panel .muted'));
    assert.match(importHint.textContent,/загруженные файлы сохраняются и не попадут в коммит/);
    const input=await waitFor(()=>q('input[name=repo]'));input.value=repo;input.form.requestSubmit();
    await waitFor(()=>q('.git-identity strong')?.textContent===repo);
    await waitFor(()=>q('.git-panel .feedback').textContent.includes('Файлов в корне доступно: 1'));
    assert.equal(linked,true);
    assert.equal(q('.git-push'),null);
    assert.equal(pushes,0);
  }finally{if(typeof window.close==="function") window.close();}
});

test('ordinary member opens installed Skills from Settings, reads sanitized Markdown without running or fetching external content', async()=>{
  const code=await buildClient(), detailRequests=[];
  const b=browserFixture(async(path,opt)=>{
    if(path==='/api/version')return json(fakeVersion);
    if(path==='/api/me')return json(users[2]);
    if(path==='/api/providers'||path==='/api/chats')return json([]);
    if(path==='/api/skills')return json([{name:'git-workflow',title:'Работа с Git',description:'Снимок и diff'},{name:'bash-check',kind:'action',requires:'approved_sandbox',title:'Проверить Bash'}]);
    if(path==='/api/skills/git-workflow'){
      detailRequests.push(opt.method);
      return json({name:'git-workflow',body:'# Инструкция\n**Прочти diff**\n\n<img src=x onerror=alert(1)>\n\n![tracking](https://bad.example/x)'});
    }
    throw new Error('Unexpected '+path);
  });
  try {
    b.window.eval(code);
    (await waitFor(()=>b.q('#settings'))).click();
    b.q('[data-tab=skills]').click();
    const card=await waitFor(()=>b.q('.skill-card'));
    assert.equal(b.q('.skill-title').textContent,'Работа с Git');
    assert.equal(b.q('.skill-summary').textContent,'Снимок и diff');
    assert.deepEqual(Array.from(b.window.document.querySelectorAll('.skill-kind'),s=>s.textContent),['Инструкция','Действие']);
    assert.match(b.q('.skill-requirement').textContent,/по режиму этого чата/);
    assert.equal(detailRequests.length,0);
    card.open=true;
    await waitFor(()=>b.q('.skill-guide strong')?.textContent==='Прочти diff');
    assert.equal(b.q('.skill-guide img'),null);
    card.open=false;card.open=true;
    assert.deepEqual(detailRequests,['GET']);
  } finally {if (typeof b.window.close==='function') b.window.close();}
});

test('chat tool controls persist opt-in, revert, and review exact Git refs through the built app',async()=>{
  const id='policy-ci',base='main',prefix='goloom/policy-c/',repo='demo/project',head='a'.repeat(40),other='b'.repeat(40);
  const chat='/api/chats/'+id,git=chat+'/git',saves=[],posts=[],prompts=[];
  let sandbox={approval:'confirm',network:'offline',artifacts:[]},catalog=true,accept=false,mode='off',branch=base,feature='',draft=true,issueAuto=false,issueDraft=null;
  const pr={number:4,title:'Новая функция',head:prefix+'fix',base,sha:head,state:'open',can_manage:true};
  const b=browserFixture(async(path,opt)=>{
    if(path==='/api/version')return json(fakeVersion);
    if(path==='/api/me')return json(users[2]);
    if(path==='/api/chats')return json([{id,title:'Git fixture'}]);
    if(path==='/api/providers'||path===chat+'/files'||path===chat+'/messages')return json([]);
    if(path===chat+'/runs/latest')return json(null);
    if(path==='/api/sandbox/status')return json({ready:true,detail:'Готова'});
    if(path===chat+'/sandbox/preferences'){
      if(opt.method==='PUT'){sandbox=JSON.parse(opt.body);saves.push(sandbox);}
      return json({...sandbox,network_available:catalog,available_artifacts:catalog?[{id:'go',filename:'go.tgz',sha256:head}]:[]});
    }
    if(path==='/api/git/settings')return json({enabled:true,public_read:true,has_key:true});
    if(path===git+'/status')return json({repo,branch,expected_head:head,changes:[],can_write:branch===feature,preview_id:'ok'});
    if(path===git+'/workflow'){
      const state=()=>({repo,branch,sha:head,issue_draft:issueDraft,issue_draft_id:issueDraft?'draft-x':'',auto_create_issues:issueAuto,base,mode,enabled:mode!=='off',has_key:true,branch_prefix:prefix,owned_branches:feature?[feature]:[],feature_branch:branch===feature?feature:''});
      if(opt.method==='GET')return json(state());
      const body=JSON.parse(opt.body);
      if(opt.method==='PUT'){assert.equal(body.repo,repo);assert.equal(body.confirm,true);mode=body.mode;issueAuto=body.auto_create_issues;return json(state());}
      posts.push(body);
      if(body.action==='create_issue'){issueDraft=null;return json({published:true,issue:{number:8,title:body.title,state:'open',url:'https://github.com/'+repo+'/issues/8'}});}
      if(body.action==='issues')return json({issues:[{number:8,title:'Сбой 504'}],may_have_more:false});
      if(body.action==='issue_view')return json({issue:{number:8,title:'Сбой 504',body:'<img src=x onerror=alert(1)>',state:'open'}});
      if(body.action==='branches')return json({branches:[{name:base,sha:other,protected:true},{name:prefix+'unowned',sha:head}]});
      if(body.action==='create_branch'){feature=branch=body.branch;return json({branch,sha:head});}
      if(body.action==='switch_branch'){branch=body.branch;return json({branch,sha:other});}
      if(body.action==='open_pr'||body.action==='pr_view')return json({pr:{...pr,draft}});
      if(body.action==='prs')return json({prs:[{...pr,draft}]});
      if(body.action==='ready_pr'){draft=false;return json({pr:{...pr,draft}});}
      if(body.action==='merge_pr')return json({merged:true,sha:other});
      if(body.action==='review_pr')return json({review_id:42});
      throw Error('Unexpected workflow op');
    }
    throw Error('Unexpected '+path);
  },'https://workspace.example/chat/'+id);
  const {window,q,all}=b;
  window.HTMLDialogElement.prototype.showModal=function(){this.open=true;};
  window.confirm=message=>{prompts.push(message);return accept;};
  const btn=t=>all('button').find(x=>x.textContent===t), forms=()=>q('.workflow-grant'), setting=()=>q('.chat-permissions');
  try{
    window.eval(await buildClient());
    (await waitFor(()=>q('#files')&&!q('#files').disabled?q('#files'):null)).click();
    const sandboxArea=await waitFor(()=>q('.sandbox-actions'));sandboxArea.open=true;
    let f=await waitFor(setting);
    assert.deepEqual([f.elements.approval.value,f.elements.network.value],['confirm','offline']);
    f.elements.approval.value='auto';f.elements.network.value='artifacts';f.elements.network.dispatchEvent(new window.Event('change'));f.requestSubmit();
    assert.equal(saves.length,0);assert.match(q('.chat-permissions .feedback').textContent,/Выберите/);
    f.querySelector('[name=artifact]').checked=true;f.requestSubmit();
    assert.equal(saves.length,0);assert.equal(prompts.length,1);
    accept=true;f.requestSubmit();
    await waitFor(()=>setting()!==f && setting()?.elements.approval.value==='auto');f=setting();
    assert.deepEqual(saves,[{approval:'auto',network:'artifacts',artifacts:['go']}]);
    f.elements.approval.value='confirm';f.elements.network.value='offline';f.requestSubmit();
    await waitFor(()=>setting()!==f&&setting()?.elements.network.value==='offline');
    assert.deepEqual(saves[1],{approval:'confirm',network:'offline',artifacts:[]});
    catalog=false;sandboxArea.open=false;await new Promise(r=>setTimeout(r,10));sandboxArea.open=true;
    await waitFor(()=>setting()?.elements.network.options[1].disabled);
    assert.match(setting().textContent,/нет доступных зависимостей/);
    q('#git-workspace').click();await waitFor(forms);
    assert.equal(forms().elements.mode.value,'off');assert.equal(btn('Создать и переключиться'),undefined);
    let g=forms();g.elements.mode.value='auto';accept=false;g.requestSubmit();assert.equal(mode,'off');
    accept=true;g.requestSubmit();await waitFor(()=>forms()!==g&&forms()?.elements.mode.value==='auto');
    let create=q('input[name=suffix]').form;create.elements.suffix.value='fix';create.requestSubmit();
    await waitFor(()=>q('.git-identity')?.textContent.includes(prefix+'fix'));
    assert.deepEqual(posts.at(-1),{action:'create_branch',branch:prefix+'fix',expected_head:head,confirm:true});
    let open=q('input[name=title]').form;open.elements.title.value='Новая функция';open.elements.body.value='Проверьте изменения';open.requestSubmit();
    await waitFor(()=>btn('Передать на ревью'));
    assert.equal(posts.at(-1).action,'open_pr');assert.equal(posts.at(-1).expected_head,head);
    assert.equal(btn('Слить PR #4'),undefined);
    accept=false;btn('Передать на ревью').click();assert.equal(posts.at(-1).action,'open_pr');
    accept=true;btn('Передать на ревью').click();await waitFor(()=>btn('Слить PR #4'));
    assert.deepEqual(posts.at(-1),{action:'ready_pr',number:4,expected_head:head,confirm:true});
    const review=q('select[name=event]').form;review.elements.body.value='Проверено';review.requestSubmit();
    await waitFor(()=>q('.git-workflow .feedback').textContent.includes('Отзыв отправлен'));
    assert.deepEqual(posts.at(-1),{action:'review_pr',number:4,expected_head:head,event:'COMMENT',body:'Проверено',confirm:true});
    accept=false;btn('Слить PR #4').click();assert.equal(posts.at(-1).action,'review_pr');assert.match(prompts.at(-1),/main/);
    accept=true;btn('Слить PR #4').click();await waitFor(()=>q('.git-panel>.feedback').textContent.includes('слит'));
    assert.deepEqual(posts.at(-1),{action:'merge_pr',number:4,expected_head:head,confirm:true});
    btn('Список веток').click();await waitFor(()=>btn('Переключиться'));assert.equal(all('button').filter(x=>x.textContent==='Переключиться').length,1);
    btn('Переключиться').click();await waitFor(()=>q('.git-panel>.feedback').textContent.includes('Рабочая ветка'));
    assert.deepEqual(posts.at(-1),{action:'switch_branch',branch:base,target_head:other,expected_head:head,confirm:true});
    g=forms();assert.equal(g.elements.autoIssues.checked,false);g.elements.autoIssues.checked=true;g.requestSubmit();
    await waitFor(()=>forms()!==g&&forms()?.elements.autoIssues.checked);assert.equal(issueAuto,true);
    g=forms();g.elements.autoIssues.checked=false;issueDraft={title:'Сбой 504',body:'Журнал задачи'};
    g.requestSubmit();await waitFor(()=>forms()!==g&&q('input[name=issueTitle]')?.value==='Сбой 504');assert.equal(issueAuto,false);
    let issue=q('input[name=issueTitle]').form;accept=false;issue.requestSubmit();assert.equal(posts.at(-1).action,'switch_branch');
    accept=true;issue.requestSubmit();await waitFor(()=>q('.git-panel>.feedback').textContent.includes('Issue #8'));
    assert.deepEqual(posts.at(-1),{action:'create_issue',title:'Сбой 504',body:'Журнал задачи',expected_head:head,preview_id:'draft-x',confirm:true});
    btn('Список Issues').click();await waitFor(()=>btn('#8 · Сбой 504'));btn('#8 · Сбой 504').click();
    await waitFor(()=>q('[data-results] pre')?.textContent.includes('<img'));assert.equal(q('[data-results] img'),null);assert.match(q('[data-results] a').href,/demo\/project\/issues\/8$/);
    g=forms();g.elements.mode.value='off';g.requestSubmit();await waitFor(()=>forms()!==g&&forms()?.elements.mode.value==='off');assert.equal(btn('Создать и переключиться'),undefined);
  }finally{if(typeof window.close==="function")window.close();}
});
