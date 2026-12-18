// Run: node scripts/tests/pulse-media.mjs /path/to/pinned/pulse-relay
// Local real Relay HTTP -> Dot-protocol MCP; no hosted Dot/model, API charge or external OAuth.
import assert from 'node:assert/strict';
import {createHash, randomBytes} from 'node:crypto';
import {once} from 'node:events';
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
  async function rpc(name,args) {
    const res=await request('/mcp',{method:'POST',headers:{...json,Authorization:'Bearer '+token,'mcp-protocol-version':'2026-07-28'},
      body:JSON.stringify({jsonrpc:'2.0',id:++id,method:'tools/call',params:{name,arguments:args,_meta}})});
    assert.equal(res.status,200);const result=(await res.json()).result;
    assert.ok(result && !result.isError && result.resultType==='complete','unexpected Dot MCP result');return result;
  }
  // Random pixels are not present in the prompt or filename. Verify decoded bytes, not a filename/placeholder.
  const pixels=randomBytes(6), raw=png(pixels), data=raw.toString('base64');
  const get=rpc('wait_for_work',{agentName:'pr_warm_transport',executionModel:'gpt-6.2-astra',reasoningEffort:'high'});
  const post=request('/v1/chat/completions',{method:'POST',headers:{...json,Authorization:'Bearer '+cfg.API_KEY,'X-Session-Id':'synthetic-media'},
    body:JSON.stringify({model:'gpt-6.2-astra',reasoning_effort:'high',messages:[{role:'user',content:[
      {type:'text',text:'Inspect the attached fixture'},{type:'image',mimeType:'image/png',data}]}]})});
  const [delivery,response]=await Promise.all([get.then(async r=>{
    assert.equal(r.structuredContent.action,'execute');
    const images=r.content.filter(b=>b.type==='image');assert.equal(images.length,1);assert.equal(images[0].mimeType,'image/png');
    const got=Buffer.from(images[0].data,'base64');assert.deepEqual(got,raw);
    assert.deepEqual(inflateSync(got.subarray(41,41+got.readUInt32BE(33))).subarray(1),pixels);
    assert.ok(!JSON.stringify(r.structuredContent).includes(data),'duplicate base64 in structuredContent');
    return rpc('deliver_work',{taskId:r.structuredContent.taskId,text:'verified locally'});
  }),post]);
  assert.equal(delivery.structuredContent.delivered,true);
  assert.equal(response.status,200);assert.equal((await response.json()).choices[0].message.content,'verified locally');
  console.log('PASS: real local Relay POST /v1/chat/completions → authenticated /mcp wait_for_work produced binary image/png; random pixels verified. Hosted Dots vision not tested.');
} finally {
  app.scheduler.close();server.close();server.closeAllConnections();db.close();
}
