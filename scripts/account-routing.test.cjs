const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname,'../internal/core/console/app.js'),'utf8');
const snippet = source.slice(source.indexOf('function showBulkAccountRouting(){'), source.indexOf('function showDetail('));
function harness(selection, result) {
 const nodes=new Map(),calls=[],jobs=[];let reset=0,html='';
 const node=id=>{if(!nodes.has(id))nodes.set(id,{value:'',disabled:false,isConnected:true,textContent:''});return nodes.get(id);};
 const context={state:{demo:false,connected:true,sessionVersion:1},accountSelection:{total:451},accountSelectionPayload:()=>selection,count:String,toast(){},$:s=>node(s.slice(1)),showDetail(s){html=s;node('bulk-routing-submit').disabled=true;},api:async(url,options)=>{calls.push({url,...options});if(result instanceof Error)throw result;return result||{id:'fixture',kind:'routing'};},resetAccountSelection(){reset++;},showJob:j=>jobs.push(j),refreshJobs:async()=>{}};
 vm.createContext(context);vm.runInContext(snippet,context);
 return {context,node,calls,jobs,get reset(){return reset;},get html(){return html;}};
}
(async()=>{
 const selection={all_matching:true,q:'fixture',status:'enabled',group_id:'group-fixture',route:'codex',plan:'free',credentials_complete:'false',imported_from:'2026-12-01',imported_to:'2026-12-08'};
 const h=harness(selection);h.context.showBulkAccountRouting();
 assert.equal(h.node('bulk-routing-submit').disabled,true);
 h.node('bulk-account-route').value='web';h.node('bulk-account-route').onchange();
 assert.equal(h.node('bulk-routing-submit').disabled,false);
 await h.node('bulk-routing-submit').onclick();
 const sent=JSON.parse(h.calls[0].body);
 assert.equal(h.calls[0].url,'/admin/accounts/routing');
 assert.deepEqual(sent,{...selection,target_route:'web'});assert.ok(!('target_plan' in sent));assert.equal(h.reset,1);assert.equal(h.jobs.length,1);
 const p=harness({ids:['one','two']});p.context.showBulkAccountRouting();p.node('bulk-account-plan').value='plus';p.node('bulk-account-plan').onchange();await p.node('bulk-routing-submit').onclick();
 assert.deepEqual(JSON.parse(p.calls[0].body),{ids:['one','two'],target_plan:'plus'});
 const bad=harness({ids:['one']},new Error('fixture server error'));bad.context.showBulkAccountRouting();bad.node('bulk-account-plan').value='pro';bad.node('bulk-account-plan').onchange();await bad.node('bulk-routing-submit').onclick();
 assert.equal(bad.node('bulk-routing-error').textContent,'fixture server error');assert.equal(bad.node('bulk-routing-submit').disabled,false);
 const empty=harness({ids:[]});empty.context.showBulkAccountRouting();assert.equal(empty.html,'');
 console.log('PASS: selected IDs/all filtered fields, keep-unchanged patch, submit gating, job display, visible error, empty selection');
})().catch(err=>{console.error(err);process.exitCode=1;});
