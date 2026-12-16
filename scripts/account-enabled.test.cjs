const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, '../internal/core/console/app.js'), 'utf8');
const snippet = source.slice(source.indexOf('function showBulkAccountEnabled('), source.indexOf('function showBulkAccountRouting('));
function harness(selection, result) {
 const nodes=new Map(), calls=[], jobs=[]; let reset=0, html='';
 const node=id=>{if(!nodes.has(id))nodes.set(id,{disabled:false,isConnected:true,textContent:''});return nodes.get(id);};
 const context={state:{demo:false,connected:true,sessionVersion:1},accountSelection:{total:451},accountSelectionPayload:()=>selection,count:String,$:s=>node(s.slice(1)),showDetail(s){html=s;},api:async(url,options)=>{calls.push({url,...options});if(result instanceof Error)throw result;return result ? await result : {id:'fixture',kind:'disable'};},resetAccountSelection(){reset++;},showJob:j=>jobs.push(j),refreshJobs:async()=>{}};
 vm.createContext(context);vm.runInContext(snippet,context);
 return {context,node,calls,jobs,get reset(){return reset;},get html(){return html;}};
}
(async()=>{
 const selection={all_matching:true,q:'batch',status:'enabled',group_id:'group',route:'codex',plan:'free',credentials_complete:'true',imported_from:'2026-12-01',imported_to:'2026-12-08'};
 const h=harness(selection);h.context.showBulkAccountEnabled(false);
 assert.ok(h.html.includes('451'));assert.ok(h.html.includes('停用'));
 assert.equal(h.calls.length,0,'confirmation must precede mutation');
 await h.node('bulk-enabled-submit').onclick();
 assert.equal(h.calls[0].url,'/admin/accounts/enabled');
 assert.deepEqual(JSON.parse(h.calls[0].body),{...selection,enabled:false});
 assert.equal(h.reset,1);assert.equal(h.jobs.length,1);
 const p=harness({ids:['one','two']});p.context.showBulkAccountEnabled(true);
 await p.node('bulk-enabled-submit').onclick();
 assert.deepEqual(JSON.parse(p.calls[0].body),{ids:['one','two'],enabled:true});
 const bad=harness({ids:['one']},new Error('fixture server error'));bad.context.showBulkAccountEnabled(false);
 await bad.node('bulk-enabled-submit').onclick();
 assert.equal(bad.node('bulk-enabled-error').textContent,'fixture server error');assert.equal(bad.reset,0);assert.equal(bad.node('bulk-enabled-submit').disabled,false);
 const empty=harness({ids:[]});empty.context.showBulkAccountEnabled(true);assert.equal(empty.html,'');
 let finish;const pending=new Promise(resolve=>{finish=resolve;});
 const once=harness({ids:['one']},pending);once.context.showBulkAccountEnabled(true);
 const first=once.node('bulk-enabled-submit').onclick();
 await once.node('bulk-enabled-submit').onclick();assert.equal(once.calls.length,1);assert.equal(once.node('bulk-enabled-submit').disabled,true);
 finish({id:'fixture',kind:'enable'});await first;
 const stale=harness({ids:['one']});stale.context.showBulkAccountEnabled(true);stale.context.state.sessionVersion++;
 await stale.node('bulk-enabled-submit').onclick();assert.equal(stale.calls.length,0);
 for(const id of ['account-selection-enable','account-selection-disable'])assert.ok(source.includes(`id="${id}"`));
 console.log('PASS: bulk enable/disable confirmation, selection filters, boolean payload, duplicate clicks, session isolation and error recovery');
})().catch(err=>{console.error(err);process.exitCode=1;});
