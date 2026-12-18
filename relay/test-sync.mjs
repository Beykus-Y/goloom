// Local integration on the *patched* pinned scheduler + HTTP. No real Dots, paid model or external requests.
import {pathToFileURL} from 'node:url';import {resolve} from 'node:path';import {once} from 'node:events';import assert from 'node:assert/strict';import {randomBytes} from 'node:crypto';
const src=async n=>import(pathToFileURL(resolve(process.argv[2],'src',n+'.js')));
const {loadConfig}=await src('config'),{openDatabase}=await src('db'),{createApp}=await src('app');
const secret=()=>randomBytes(32).toString('hex'), key=secret(),model='gpt-6.2-astra-ultra';
const cfg=loadConfig({PUBLIC_URL:'https://pulse.example.com',API_KEY:key,OWNER_CODE:secret(),EVENT_KEY:randomBytes(32).toString('base64url'),WARM_POOL_SIZE:0,POLL_WAIT_MS:10000,CLAIM_TIMEOUT_MS:3000});
const db=openDatabase(':memory:'),app=createApp(db,cfg),server=app.listen(0,'127.0.0.1');await once(server,'listening');
const w={openaiSession:'fixture-a',windowId:'w1'},b={openaiSession:'fixture-b',windowId:'w2'}, args={agentName:'fixture',executionModel:'gpt-6.2-astra',reasoningEffort:'ultra'};
const schemas=[{type:'function',function:{name:'get_fixture',description:'fixture',parameters:{type:'object',properties:{}}}}], sid=secret(),hash=secret(),token=()=>randomBytes(16).toString('hex');
async function post(message,next,parent,toolDefs){const req=await fetch('http://127.0.0.1:'+server.address().port+(parent?'/v1/goloom/sync-v1':'/v1/chat/completions'),{method:'POST',headers:{authorization:'Bearer '+key,'content-type':'application/json','x-session-id':sid},body:JSON.stringify({model,stream:true,messages:[{role:'user',content:message}],tools:toolDefs,goloom_sync:{next,parent,tools:hash}})});assert.equal(req.headers.get('x-goloom-sync'),'1');return req.text()}
try{
 const t1=token(),wait=app.scheduler.waitForWork(args,w),r1=post('first/history',t1,undefined,schemas),j1=await wait;
 assert.deepEqual(j1.localTools,schemas);app.scheduler.deliverWork({taskId:j1.taskId,text:'OK-A'},w);assert.match(await r1,/OK-A/);
 const t2=token(),hot=app.scheduler.waitForWork(args,w),r2=post('delta only',t2,t1,undefined),j2=await hot;
 assert.equal(j2.localToolsUnchanged,true);assert.equal(j2.localTools,undefined);assert.equal(j2.messages.length,1);assert.equal(j2.messages[0].content,'delta only');
 app.scheduler.deliverWork({taskId:j2.taskId,text:'OK-B'},w);assert.match(await r2,/OK-B/);
 // No matching hot waiter is parked. Reject before delivering delta to a replacement.
 const other=app.scheduler.waitForWork({...args,agentName:'fixture-b'},b);assert.match(await post('private delta',token(),t2,undefined),/goloom_cold/);
 const reset=post('bounded bootstrap for replacement',token(),undefined,schemas),j3=await other;
 assert.deepEqual(j3.localTools,schemas);assert.equal(j3.messages[0].content,'bounded bootstrap for replacement');app.scheduler.deliverWork({taskId:j3.taskId,text:'RESET'},b);assert.match(await reset,/RESET/);
 // A late receipt from before a crash cannot start a second task or be applied to a different session.
 const orphan=await fetch('http://127.0.0.1:'+server.address().port+'/v1/goloom/sync-v1',{method:'POST',headers:{authorization:'Bearer '+key,'content-type':'application/json','x-session-id':sid},body:JSON.stringify({model,stream:true,messages:[{role:'tool',tool_call_id:'missing',content:'already ran'}]})});assert.match(await orphan.text(),/No live tool invocation/);
 console.log('PASS real relay: bootstrap -> same worker delta without schema -> cold rejection -> new worker bootstrap');
}finally{app.scheduler.close();server.close();server.closeAllConnections();db.close()}
