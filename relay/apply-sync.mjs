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
