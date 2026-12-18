import test from 'node:test';
import assert from 'node:assert/strict';
import {JSDOM} from 'jsdom';
import {readEvents, api, ApiError} from '../src/api.js';
import {providerError,errorText} from "../src/errors.js";
import {markdownRenderer} from '../src/markdown.js';

const encoder = new TextEncoder();
const from = chunks => new ReadableStream({
  start(controller) {
    for (const chunk of chunks) controller.enqueue(typeof chunk === 'string' ? encoder.encode(chunk) : chunk);
    controller.close();
  },
});

test('SSE handles sliced CRLF, multiple data lines, comments, and UTF-8 bytes', async () => {
  const events = [];
  const buffer = encoder.encode(': comment\r\nevent: status\r\ndata: {\r\ndata: "state": "running"}\r\n\r\nevent: delta\ndata: {"content":"Hello, мир 🌎"}\r\r');
  await readEvents(from([...buffer].map(b=>Uint8Array.of(b)).concat('event: done\ndata: {}\n\n')),(...args)=>events.push(args));
  assert.deepEqual(events,[['status',{state:'running'}],['delta',{content:'Hello, мир 🌎'}],['done',{}]]);
});
test('SSE rejects a truncated response and never dispatches an incomplete event', async () => {
  const events = [];
  await assert.rejects(readEvents(from(['event: delta\ndata: {"content":"incomplete"}']),(type)=>events.push(type)),/поток ответа прервался/i);
  assert.deepEqual(events,[]);
});
test('SSE rejects a malformed data payload', async () => {
  await assert.rejects(readEvents(from(['event: delta\ndata: broken\n\n']),()=>{}),SyntaxError);
});
test('SSE requires HTTP success and explicit stream MIME type', async t => {
  t.mock.method(globalThis,'fetch',async () => new Response('oops',{headers:{'content-type':'text/plain'}}));
  await assert.rejects(api('/fixture',{method:'POST',stream:true}),e=>e instanceof ApiError && /поток ответа/i.test(e.message));
});
test('mutation sets browser cookie + CSRF request semantics without leaking secrets in URL', async t => {
  let request;
  t.mock.method(globalThis,'fetch',async (path,options) => {
    request = {path,options};
    return new Response(null,{status:204});
  });
  assert.equal(await api('/providers',{method:'POST',body:{api_key:'dummyfixture'}}),null);
  assert.equal(request.path,'/api/providers');
  assert.equal(request.options.credentials,'same-origin');
  assert.equal(request.options.redirect,'error');
  assert.equal(request.options.headers['X-GoLoom'],'1');
  assert.equal(request.options.headers['Content-Type'],'application/json');
  assert.deepEqual(JSON.parse(request.options.body),{api_key:'dummyfixture'});
  const data = new FormData(); data.set('file', new Blob(['text']), 'demo.txt');
  await api('/chats/demo/files',{method:'POST',body:data});
  assert.equal(request.options.headers['Content-Type'],undefined);
  assert.equal(request.options.body,data);
});

const windowObject = new JSDOM().window;
const render = markdownRenderer(windowObject);
function fragment(source) {
  const div = windowObject.document.createElement('div');
  div.innerHTML = render(source);
  return div;
}

test('Markdown blocks raw tags, remote images, unsafe and credentialed links', () => {
  const doc = fragment('<img src="https://example.test/a" onerror="handler()">\n\n![loading pixel](https://example.test/pixel)\n\n[relative](/api/auth/logout) [bad](ftp://example.test/abc) [auth](https://username:password@example.test) [https](https://example.test/page)');
  assert.equal(doc.querySelectorAll('img,iframe,video,[onerror],[src]').length,0);
  assert.equal(doc.querySelectorAll('a').length,1);
  const a = doc.querySelector('a');
  assert.equal(a.getAttribute('href'),'https://example.test/page');
  assert.equal(a.getAttribute('target'),'_blank');
  assert.equal(a.getAttribute('rel'),'noopener noreferrer');
  assert.equal(a.getAttribute('referrerpolicy'),'no-referrer');
});
test('Markdown allows common highlighted syntax, inline math and display KaTeX, but not trusted TeX links', () => {
  const doc = fragment('**Bold** and $x^2$\n\n$$\n\\frac{1}{2}\n$$\n\n```go\nfunc hello() {}\n```\n\n$\\href{https://example.test}{unsafe}$');
  assert.equal(doc.querySelector('strong').textContent,'Bold');
  assert.ok(doc.querySelector('.hljs-keyword'));
  assert.ok(doc.querySelector('.katex math'));
  assert.ok(doc.querySelector('.katex-display .mfrac'));
  assert.equal(doc.querySelectorAll('a').length,0);
});

test('provider failures have actionable Russian guidance and hide arbitrary upstream messages', () => {
  assert.match(providerError({error:'Model provider returned HTTP 401'}),/API-ключ/);
  assert.match(providerError({error:'Model provider returned HTTP 429'}),/квот/);
  assert.match(providerError({error:'Model provider returned HTTP 504'}),/подписку Dot/);
  assert.match(providerError({error:'unexpected raw provider credential fixture'}),/Проверьте провайдера/);
  assert.match(errorText(new ApiError(403,'Invalid, expired, or used invitation')),/Код приглашения/);
});

test('structured provider validation survives the API client without exposing raw data', async t=>{
  t.mock.method(globalThis,'fetch',async()=>Response.json({error:'internal context',code:'provider_host_not_allowed'},{status:400}));
  await assert.rejects(api('/providers',{method:'POST',body:{}}),error=>{
    assert.equal(error.code,'provider_host_not_allowed');
    assert.match(errorText(error),/публичный домен/);
    return true;
  });
});
