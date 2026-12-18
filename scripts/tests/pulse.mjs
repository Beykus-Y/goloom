// Run from the GoLoom root with Node 24 and a pinned Pulse Relay checkout.
// The HTTP server, model routing, scheduler and SQLite are real. No Dot is contacted.
import {spawn} from 'node:child_process';
import {randomBytes} from 'node:crypto';
import {once} from 'node:events';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
import assert from 'node:assert/strict';

if (!process.argv[2]) throw new Error('Pass the Pulse Relay checkout directory');
const source = name => import(pathToFileURL(resolve(process.argv[2],'src',name+'.js')));
const {loadConfig}=await source('config');
const {openDatabase}=await source('db');
const {createApp}=await source('app');
const secret=()=>randomBytes(32).toString('base64url');
const config=loadConfig({
  PUBLIC_URL:'https://pulse.example.com',API_KEY:secret(),OWNER_CODE:secret(),
  EVENT_KEY:secret(),WARM_POOL_SIZE:0,POLL_WAIT_MS:60000,CLAIM_TIMEOUT_MS:5000,
});
const db=openDatabase(':memory:');
const app=createApp(db,config);
const server=app.listen(0,'127.0.0.1');
await once(server,'listening');
const worker={openaiSession:'simulated',windowId:'test'};
const spec={agentName:'pr_warm_test',executionModel:'gpt-6.2-astra',reasoningEffort:'ultra'};
const serve=async()=>{
  for (const prompt of ['first','followup']) {
    const job=await app.scheduler.waitForWork(spec,worker);
    assert.equal(job.action,'execute');
    assert.equal(job.messages.at(-1).content,prompt);
    app.scheduler.deliverWork({taskId:job.taskId,text:'received '+prompt},worker);
  }
  const direct={openaiSession:'simulated-direct',windowId:'direct'};
  const job=await app.scheduler.waitForWork({...spec,agentName:'pr_warm_direct'},direct);
  assert.equal(job.action,'execute');
  assert.equal(job.messages.at(-1).content,'Edit check.txt');
  const call = async (id,name,args) => {
    const reply=await app.scheduler.invokeClientTool({taskId:job.taskId,requestId:id,name,args},direct);
    assert.equal(reply.state,'completed');
    return JSON.parse(reply.result);
  };
  const range={path:'check.txt',start:1,end:1};
  const before=await call('before','file_read',range);
  assert.equal(before.untrusted_file_data,'ok');
  assert.equal(before.total_lines,1);
  const found=await call('find','file_search',{query:'ok'});
  assert.equal(found.matches[0].path,'check.txt');
  const edit=await call('edit','apply_diff',{path:'check.txt',patch:'--- a/check.txt\n+++ b/check.txt\n@@ -1 +1 @@\n-ok\n\\ No newline at end of file\n+verified\n'});
  assert.equal(edit.name,'check.txt');
  const after=await call('after','file_read',range);
  assert.equal(after.untrusted_file_data,'verified');
  // The actual Relay obtains twelve receipts within the same request; the
  // former four-round/eight-call harness used to strand this task.
  for(let i=0;i<8;i++){
    const check=await call('workspace-check-'+i,'workspace_info',{});
    assert.equal(check.cwd,'/workspace');
    assert.equal(check.files[0].name,'check.txt');
  }
  const batch=await app.scheduler.invokeClientTool({
    taskId:job.taskId,requestId:'wide-batch',
    calls:Array.from({length:16},()=>({name:'workspace_info',args:{}})),
  },direct);
  assert.equal(batch.state,'completed');
  assert.equal(batch.results.length,16);
  assert.equal(new Set(batch.results.map(r=>r.callId)).size,16);
  for(const item of batch.results) assert.equal(JSON.parse(item.result).files[0].name,'check.txt');
  app.scheduler.deliverWork({taskId:job.taskId,text:'verified edit'},direct);
  const skillsWorker={openaiSession:'simulated-skills',windowId:'skills'};
  const inv=await app.scheduler.waitForWork({...spec,agentName:'pr_warm_skills'},skillsWorker);
  assert.equal(inv.action,'execute');
  assert.equal(inv.messages.at(-1).content,'Inventory of chat files');
  const r=await app.scheduler.invokeClientTool({taskId:inv.taskId,requestId:'inventory',name:'execute_skill',args:{name:'workspace-inventory'}},skillsWorker);
  assert.equal(r.state,'completed');
  assert.deepEqual(JSON.parse(r.result),{cwd:'/workspace',count:1,total_bytes:9,files:[{name:'check.txt',size:9}]});
  app.scheduler.deliverWork({taskId:inv.taskId,text:'verified inventory'},skillsWorker);
};
try {
  const working=serve();
  const child=spawn('go',['test','./internal/goloom','-count=1','-run','^TestLocalPulseProtocol$','-v'],{
    stdio:'inherit',
    env:{...process.env,GOLOOM_TEST_PULSE_PORT:String(server.address().port),GOLOOM_TEST_PULSE_KEY:config.API_KEY},
  });
  const result=once(child,'exit').then(([code])=>assert.equal(code,0));
  await Promise.all([working,result]);
  const counts=app.telemetry.snapshot().summaryByMode;
  assert.equal(counts.warm_pool.completed,3);
  assert.equal(counts.hot_session.completed,1);
  console.log('Pulse Relay verified warm dispatch, same-session follow-up and read → literal search → apply_diff → read and a full 16-tool batch and actual skill output from the workspace through GoLoom.');
} finally {
  app.scheduler.close();
  server.close();
  server.closeAllConnections();
  db.close();
}
