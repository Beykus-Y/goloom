// Narrow, fail-closed overlay for the pinned upstream, not a second scheduler.
// GoLoom sends deltas only when the exact original live waiter can receive them.
// The relay keeps full schemas to validate calls but omits their duplication in MCP.
import {readFileSync,writeFileSync} from "node:fs";
import {createHash} from "node:crypto";
import {join} from "node:path";
const dir=process.argv[2];if(!dir)throw Error("pass pinned Pulse checkout");
function edit(file,expected,mutate){
 const path=join(dir,"src",file),raw=readFileSync(path);
 if(createHash("sha256").update(raw).digest("hex")!==expected)throw Error("unexpected upstream "+file);
 const before=raw.toString().replaceAll("\r\n","\n");
 const after=mutate(before);if(before===after)throw Error("empty overlay");
 writeFileSync(path, after);
}
edit("chat-api.js","56f662d5337a765f0d3c286852a097a34748f925d5e2f1bb0f6d6de59dc09029",s=>s
 .replace("app.post('/v1/chat/completions'", "app.post(['/v1/chat/completions','/v1/goloom/sync-v1']")
 .replace("const toolChoice = body.tool_choice;",`const gs=body.goloom_sync;
    const sync=(gs && /^[0-9a-f]{32}$/.test(gs.next) && /^[0-9a-f]{64}$/.test(gs.tools) &&
      (gs.parent===undefined || /^[0-9a-f]{32}$/.test(gs.parent)) && explicitSession) ? gs : null;
    if(sync) res.setHeader("X-GoLoom-Sync","1");
    const toolChoice = body.tool_choice;`)
 .replaceAll("scheduler.submit({","scheduler.submit({ goloomSync:sync,")
 .replaceAll("code: String(status)","code: result?.goloomCold ? 'goloom_cold' : String(status)"));
edit("scheduler.js","3380aaabeef94c4ab9348fe0bcbbccd1088c00e833cebeb1450e70e05202180d",s=>s
 .replace("async submit({","async submit({\n    goloomSync = null,")
 .replace("this.hotSessionWaiters = new Map();","this.hotSessionWaiters = new Map();\n    this.goloomContexts = new Map();")
 .replace("const taskId = `tsk_",`// No await between this check and the original hot-session delivery.
    let cachedTools=false;
    if(goloomSync?.parent){
      const ctx=this.goloomContexts.get(sessionHash),waiter=this.hotSessionWaiters.get(sessionHash);
      if(!ctx || ctx.token!==goloomSync.parent || !waiter || waiter.settled ||
        ctx.worker!==waiter.workerHash || !matchesModelAndEffort(route,waiter.executionModel,waiter.reasoningEffort) ||
        (tools==null && ctx.hash!==goloomSync.tools)){
        this.#releaseSessionSlot(sessionKey,'reserved');
        return {ok:false,status:409,goloomCold:true,error:'Context requires bootstrap'};
      }
      if(tools==null){tools=ctx.tools;cachedTools=true}
    }
    const taskId = \`tsk_`)
 .replace("tools: Array.isArray(tools) ? tools : null,","goloomSync,cachedTools,\n      tools: Array.isArray(tools) ? tools : null,")
 .replace("task.workerHash = workerHash;",`task.workerHash = workerHash;
    if(task.goloomSync){
      // Invalidate prior entries for this physical worker, even for warm rebinds.
      for(const [k,v] of this.goloomContexts)if(v.worker===workerHash)this.goloomContexts.delete(k);
      this.goloomContexts.delete(task.sessionHash);
      if(this.goloomContexts.size>=128)this.goloomContexts.delete(this.goloomContexts.keys().next().value);
      if(JSON.stringify(task.tools||[]).length<=16384)
        this.goloomContexts.set(task.sessionHash,{worker:workerHash,token:task.goloomSync.next,hash:task.goloomSync.tools,tools:task.tools});
    }`)
 .replaceAll("localTools: task.tools,","...(task.cachedTools ? {localToolsUnchanged:true} : {localTools:task.tools}),")
 .replace("    // If the same session has an abandoned waiting_tool task", `    if (receipts.size && /^[a-f0-9]{64}$/.test(resolvedSessionId)) {
      return {ok:false,status:409,error:'No live tool invocation for this session'};
    }
    // If the same session has an abandoned waiting_tool task`)
 // The upstream fallback accepts a matching tool_call_id from any session. An
 // explicit GoLoom session must never attach its receipt to another owner's task.
 .replace("if (!matchedTask) {","if (!matchedTask && !/^[a-f0-9]{64}$/.test(resolvedSessionId)) {")
);

// Vision overlay: return pixels out-of-band from structuredContent as before,
// but let the active bound worker re-read one small attachment, and report only
// bounded transport metadata to its own request. No public media URL or store.
function update(file,before,after) {
 const p=join(dir,'src',file),old=readFileSync(p,'utf8');
 if(old.split(before).length!==2)throw Error('vision overlay anchor mismatch in '+file);
 writeFileSync(p,old.replace(before,after));
}
update('scheduler.js','  claimWork({',`  readTaskImage({taskId,index},identity) {
    const {workerHash}=normalizeWorkerIdentity(identity);
    const task=this.tasks.get(taskId);
    if (!task || !workerHash || task.workerHash!==workerHash ||
        !['claimed','waiting_tool'].includes(task.status)) {
      throw makeError('No active attachment for this worker',403);
    }
    const img=Number.isInteger(index) && index>=0 && index<8 && collectTurnImages(task.messages)[index];
    if (!img || !['image/png','image/jpeg','image/webp'].includes(img.mimeType) ||
        !img.data || img.data.length>4*Math.ceil(28672/3) ||
        Buffer.byteLength(img.data,'base64')>28672) throw makeError('Image not available',404);
    task.goloomImageReads??=new Set();
    if(task.goloomImageReads.has(index))throw makeError('Already re-read this image',409);
    task.goloomImageReads.add(index);
    return {taskId:task.taskId,index,_mcpImages:[img]};
  }

  reportImageBlocks(taskId,stage,blocks) {
    const task=this.tasks.get(taskId);
    if(!task?.goloomSync || !blocks.length || blocks.length>8 ||
       !blocks.every(b=>b.mimeType==='image/jpeg'))return;
    const bytes=blocks.reduce((n,b)=>n+Buffer.byteLength(b.data,'base64'),0);
    if(bytes<1 || bytes>28672)return;
    const meta={stage,count:blocks.length,bytes,mimeType:'image/jpeg'};
    // Fixed fields only; never log content, identifiers, URL or bearer.
    console.info('[goloom-media]',JSON.stringify(meta));
    task.httpWaiter?.onDelta?.({type:'goloom_media',meta});
  }

  claimWork({`);
update('chat-api.js',"if (typeof chunk === 'object' && chunk.type === 'reasoning')",`if (typeof chunk === 'object' && chunk.type === 'goloom_media') {
            res.write('data: '+JSON.stringify({goloom_media:chunk.meta})+'\\n\\n');
            return;
          }
          if (typeof chunk === 'object' && chunk.type === 'reasoning')`);
edit('mcp-server.js','504c5e1cea3ca43ad9ade4eea7fb1cbcdf20d7cc0060b46ac49cb3fe73ce7016',s=>s
 .replace("  '4. Milestone updates:", "  'Images: claim_work / wait_for_work return pixels in result.content image blocks, not structuredContent. In a JS tool runner, explicitly emit each image block with image(block). Never log or print the raw response or base64. If a promised image is absent, re-read it once using read_task_image for this task and index; if pixels are still unavailable, say so without guessing.',\n  '4. Milestone updates:")
 .replace('  return okToolResult(result);',`  const wire=okToolResult(result), blocks=wire.content.filter(b=>b.type==='image');
  if(blocks.length && ['claim_work','wait_for_work','read_task_image'].includes(toolName)) {
    const hint="Inspect the actual image in this MCP result's content[]. In a JS tool runner, use image(block) for each type=image block. A filename or this note alone is not visual evidence. If absent, call read_task_image once for this active task and zero-based index.";
    wire.structuredContent={...wire.structuredContent,imageCount:blocks.length,imageHandling:hint};
    wire.content[0]={type:'text',text:JSON.stringify(wire.structuredContent)};
    scheduler.reportImageBlocks(result.taskId,toolName==='read_task_image'?'mcp_reread':'mcp_built',blocks);
  }
  return wire;`)
 .replace('  // 4. invoke_client_tool',`  mcpServer.tool('read_task_image','Re-read one image block of this active task, once per image index. Does not publish files.',
    {taskId:z.string().min(1).max(128),index:z.number().int().min(0).max(7)},
    {readOnlyHint:true,destructiveHint:false,idempotentHint:false,openWorldHint:false},
    async(args,extra)=>{try{
      return handleToolOutcome('read_task_image',args,scheduler.readTaskImage(args,extractWorkerIdentity(extra)),advisor);
    }catch(err){return errToolResult(err,{toolName:'read_task_image',args,advisor});}});
  // 4. invoke_client_tool`));
