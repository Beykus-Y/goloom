// Run: node scripts/tests/pulse-media.mjs /path/to/pinned/pulse-relay
// Local real Relay HTTP -> Dot-protocol MCP; no hosted Dot/model, API charge or external OAuth.
import assert from 'node:assert/strict';
import {createHash, randomBytes} from 'node:crypto';
import {once} from 'node:events';
import {spawnSync} from 'node:child_process';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
import {deflateSync,inflateSync,crc32} from 'node:zlib';

if (!process.argv[2]) throw Error('Pass the pinned Pulse Relay checkout');
const upstream = module => import(pathToFileURL(resolve(process.argv[2],'src',module+'.js')));
const {loadConfig}=await upstream('config'), {openDatabase}=await upstream('db'), {createApp}=await upstream('app');
const secret=()=>randomBytes(32).toString('base64url');
const cfg=loadConfig({PUBLIC_URL:'https://pulse.example.com',API_KEY:secret(),OWNER_CODE:secret(),
  EVENT_KEY:secret(),WARM_POOL_SIZE:0,POLL_WAIT_MS:10000,CLAIM_TIMEOUT_MS:7000});
const db=openDatabase(':memory:'), app=createApp(db,cfg), server=app.listen(0,'127.0.0.1');
await once(server,'listening');
const root='http://127.0.0.1:'+server.address().port;
const signal=AbortSignal.timeout(12000);
const request=(path,init={})=>fetch(root+path,{signal,redirect:'manual',...init});
const json={'Content-Type':'application/json'}, form={'Content-Type':'application/x-www-form-urlencoded'};

function png(pixels) {
  function chunk(name,data){
    const type=Buffer.from(name), buf=Buffer.alloc(12+data.length);
    buf.writeUInt32BE(data.length); type.copy(buf,4); data.copy(buf,8);
    buf.writeUInt32BE(crc32(Buffer.concat([type,data])),8+data.length);
    return buf;
  }
  const header=Buffer.alloc(13); header.writeUInt32BE(2,0);header.writeUInt32BE(1,4);header[8]=8;header[9]=2;
  return Buffer.concat([Buffer.from('89504e470d0a1a0a','hex'),chunk('IHDR',header),
    chunk('IDAT',deflateSync(Buffer.concat([Buffer.from([0]),pixels]))),chunk('IEND',Buffer.alloc(0))]);
}
async function authorizeTestWorker(){
  const uri='https://chatgpt.com/connector_platform_oauth_redirect', scope='mcp:read mcp:write';
  const reg=await request('/register',{method:'POST',headers:json,body:JSON.stringify({
    client_name:'Ephemeral media transport test',redirect_uris:[uri],token_endpoint_auth_method:'none',scope})});
  assert.equal(reg.status,201);
  const {client_id}=await reg.json(), verifier=secret(), challenge=createHash('sha256').update(verifier).digest('base64url');
  const params=new URLSearchParams({client_id,redirect_uri:uri,response_type:'code',scope,
    code_challenge_method:'S256',code_challenge:challenge});
  const page=await request('/authorize?'+params); assert.equal(page.status,200);
  const nonce=(await page.text()).match(/name="nonce"\s+value="([^"]+)"/)?.[1];assert.ok(nonce);
  const approved=await request('/authorize',{method:'POST',headers:{...form,Origin:cfg.PUBLIC_URL},
    body:new URLSearchParams({owner_code:cfg.OWNER_CODE,action:'approve',nonce})});
  assert.equal(approved.status,303);
  const code=new URL(approved.headers.get('location')).searchParams.get('code');assert.ok(code);
  const token=await request('/token',{method:'POST',headers:form,body:new URLSearchParams({
    grant_type:'authorization_code',code,code_verifier:verifier,client_id,redirect_uri:uri})});
  assert.equal(token.status,200);return (await token.json()).access_token;
}
try {
  const token=await authorizeTestWorker(); assert.ok(token);
  const _meta={'openai/session':'fixture-session',windowId:'fixture-window','io.modelcontextprotocol/protocolVersion':'2026-07-28'};
  let id=0;
  async function jsonrpc(method,params) {
    const res=await request('/mcp',{method:'POST',headers:{...json,Authorization:'Bearer '+token,'mcp-protocol-version':'2026-07-28'},
      body:JSON.stringify({jsonrpc:'2.0',id:++id,method,params})});
    assert.equal(res.status,200);const obj=await res.json();assert.ok(obj.result,'unexpected Dot MCP JSON-RPC response');
    return obj.result;
  }
  async function rpc(name,args,meta=_meta,expectedError=false) {
    const result=await jsonrpc('tools/call',{name,arguments:args,_meta:meta});
    assert.equal(result.isError===true,expectedError,'unexpected tool result: '+name);
    assert.equal(result.resultType,'complete');return result;
  }
  assert.ok((await jsonrpc('tools/list',{_meta})).tools.some(t=>t.name==='read_task_image'));
  const model='gpt-6.2-astra', args={agentName:'pr_warm_transport',executionModel:model,reasoningEffort:'high'};
  const sid=randomBytes(32).toString('hex'), tools=randomBytes(32).toString('hex');
  const post=content=>request('/v1/chat/completions',{method:'POST',headers:{...json,Authorization:'Bearer '+cfg.API_KEY,'X-Session-Id':sid},
    body:JSON.stringify({model,stream:true,reasoning_effort:'high',goloom_sync:{next:randomBytes(16).toString('hex'),tools},
      messages:[{role:'user',content}]})});
  // New private control each run: no palette, filename hints or answer in text.
  // PNG byte-for-byte, followed by JPEG (same type sent by GoLoom raster()).
  const pixels=randomBytes(6), raw=png(pixels);
  const jpeg=spawnSync('ffmpeg',['-hide_banner','-loglevel','error','-i','pipe:0','-frames:v','1','-threads','1','-c:v','mjpeg','-f','image2pipe','pipe:1'],{input:raw,maxBuffer:16384});
  assert.equal(jpeg.status,0,'ffmpeg is required for JPEG path');
  for(const [mime,bytes] of [['image/png',raw],['image/jpeg',jpeg.stdout],[null,null]]) {
    const wait=rpc('wait_for_work',args), content=[{type:'text',text:'Inspect the attached fixture, if any'}];
    const data=bytes?.toString('base64');
    if(data)content.push({type:'image',mimeType:mime,data});
    const http=post(content), r=await wait;
    assert.equal(r.structuredContent.action,'execute');
    const taskId=r.structuredContent.taskId,images=r.content.filter(b=>b.type==='image');
    const reread={taskId,index:0};
    if(mime){
      assert.equal(images.length,1);assert.equal(images[0].mimeType,mime);
      const got=Buffer.from(images[0].data,'base64');assert.deepEqual(got,bytes);
      if(mime==='image/png')assert.deepEqual(inflateSync(got.subarray(41,41+got.readUInt32BE(33))).subarray(1),pixels);
      assert.equal(r.structuredContent.imageCount,1);
      assert.ok(r.content.filter(b=>b.type==='text').every(b=>!b.text.includes(data)));
      assert.ok(!JSON.stringify(r.structuredContent).includes(data));
      const foreign=await rpc('read_task_image',reread,{..._meta,windowId:'foreign'},true);
      assert.equal(foreign.content.filter(b=>b.type==='image').length,0);
      assert.ok(!JSON.stringify(foreign).includes(data));
      const again=await rpc('read_task_image',reread);
      assert.deepEqual(again.content.filter(b=>b.type==='image'),images);
      assert.ok(!JSON.stringify(again.structuredContent).includes(data));
      await rpc('read_task_image',reread,_meta,true);
    }else{
      assert.equal(images.length,0);assert.equal(r.structuredContent.imageCount,undefined);
      await rpc('read_task_image',reread,_meta,true);
    }
    const delivered=await rpc('deliver_work',{taskId,text:'fixture complete'});
    assert.equal(delivered.structuredContent.delivered,true);
    const response=await http;assert.equal(response.status,200);const chunks=await response.text();
    assert.match(chunks,/fixture complete/);
    const acks=chunks.split('\n').filter(l=>l.startsWith('data: {')).map(l=>JSON.parse(l.slice(6)).goloom_media).filter(Boolean);
    assert.deepEqual(acks,mime==='image/jpeg'?['mcp_built','mcp_reread'].map(stage=>({stage,count:1,bytes:bytes.length,mimeType:mime})):[]);
    await rpc('read_task_image',reread,_meta,true); // cannot revive a finished lease
  }
  // A file read mid-task is a tool receipt, not another user attachment.
  const schema={type:'function',function:{name:'workspace_image',description:'View chat file',parameters:{type:'object',properties:{path:{type:'string'}},required:['path']}}};
  const headers={...json,Authorization:'Bearer '+cfg.API_KEY,'X-Session-Id':sid};
  const waiting=rpc('wait_for_work',args);
  const opening=request('/v1/chat/completions',{method:'POST',headers,body:JSON.stringify({model,stream:true,reasoning_effort:'high',tools:[schema],messages:[{role:'user',content:'Read a stored file'}]})});
  const taskId=(await waiting).structuredContent.taskId;
  const invocation={taskId,requestId:'image-fixture',name:'workspace_image',args:{path:'fixture.png'}};
  const pending=rpc('invoke_client_tool',invocation);
  const opened=await(await opening).text();
  const idLine=opened.split('\n').filter(l=>l.startsWith('data: {')).map(l=>JSON.parse(l.slice(6))).find(p=>p.choices?.[0]?.delta?.tool_calls?.[0]?.id);
  const callId=idLine?.choices[0].delta.tool_calls[0].id;assert.ok(callId,'Relay emitted a tool call ID');
  const data=jpeg.stdout.toString('base64');
  const payload=JSON.stringify({model,stream:true,reasoning_effort:'high',messages:[{role:'tool',tool_call_id:callId,content:[{type:'text',text:'Inspect the image block'},{type:'image',mimeType:'image/jpeg',data}]}]});
  const foreign=await request('/v1/goloom/sync-v1',{method:'POST',headers:{...headers,'X-Session-Id':randomBytes(32).toString('hex')},body:payload});
  assert.match(await foreign.text(),/No live tool invocation/);
  const continuation=request('/v1/goloom/sync-v1',{method:'POST',headers,body:payload});
  let got=await pending;
  if(got.structuredContent.state==='pending')got=await rpc('poll_tool_result',{taskId,callId:got.structuredContent.callId});
  assert.equal(got.structuredContent.state,'completed');
  assert.deepEqual(got.content.filter(b=>b.type==='image'),[{type:'image',mimeType:'image/jpeg',data}]);
  assert.ok(!JSON.stringify(got.structuredContent).includes(data));
  assert.ok(got.content.filter(b=>b.type==='text').every(b=>!b.text.includes(data)));
  await rpc('deliver_work',{taskId,text:'tool image verified'});
  assert.match(await(await continuation).text(),/tool image verified/);
  console.log('PASS image tool receipt: same-lease typed JPEG in actual invoke/poll MCP response, no base64 in text/structured content, wrong session rejected.');
  console.log('PASS real Relay → Dot MCP: random PNG pixels; JPEG binary + two SSE receipts; image-free control, discovery, cross-worker/duplicate/finished reads denied. Hosted Dots vision not tested.');
} finally {
  app.scheduler.close();server.close();server.closeAllConnections();db.close();
}
