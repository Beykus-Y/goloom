import test from 'node:test';
import assert from 'node:assert/strict';
import {JSDOM} from 'jsdom';
import {build} from 'vite';
import {fileURLToPath} from 'node:url';

const workspace = fileURLToPath(new URL('../',import.meta.url));
const json = (body,status=200) => Response.json(body,{status});
const encoder = new TextEncoder();
const buildClient = async () => {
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
  const link = {repo:'demo/repository',branch:'main',expected_head:'fixture-head',preview_id:'fixture-preview'};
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
    if (path === '/api/chats/chat-fixture/messages' && method === 'POST') {
      assert.deepEqual(JSON.parse(options.body),{content:'Example dialogue',provider_id:'fixture',model:'fixture/model'});
      const stream = new ReadableStream({
        start(controller) {
          controller.enqueue(encoder.encode('event: status\ndata: {"name":"provider","state":"running"}\n\n'));
          setTimeout(()=>{
            files = [{name:'summary.md',size:23}];
            controller.enqueue(encoder.encode('event: delta\ndata: {"content":"**Reply** with $x^2$"}\n\nevent: done\ndata: {}\n\n'));
            controller.close();
          },42);
        }
      });
      return new Response(stream,{headers:{'content-type':'text/event-stream; charset=utf-8'}});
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
      assert.deepEqual(JSON.parse(options.body),{repo:link.repo,branch:link.branch});
      imported = true;
      return json({},201);
    }
    if (path === git+'/diff?name=summary.md') return json({diff:'+ Example result'});
    if (path === git+'/push' && method === 'POST') {
      assert.deepEqual(JSON.parse(options.body),{expected_head:'fixture-head',preview_id:'fixture-preview',message:'Example commit',confirm:true});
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
    const diff = await waitFor(()=>q('button[aria-label="View diff for summary.md"]'));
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
    await waitFor(()=>q('.git-panel .feedback')?.textContent === 'Pushed commit fixture-commit.');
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
