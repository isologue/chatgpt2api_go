const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const source=fs.readFileSync('internal/core/console/app.js','utf8');
const html=fs.readFileSync('internal/core/console/index.html','utf8');
 const nodes=new Map(),calls=[],downloads=[],loads=[],toasts=[];let detailHTML='';
const node=id=>{
 if(!nodes.has(id))nodes.set(id,{value:'',disabled:false,handlers:{},addEventListener(event,fn){this.handlers[event]=fn;},insertAdjacentHTML(){},classList:{toggle(){}}});
 return nodes.get(id);
};
node('accounts-import').parentElement={insertAdjacentHTML(){}};
node('accounts-credentials-complete').value='true';
const state={connected:true,demo:false,accountSort:{field:'',order:''},lists:{accounts:{items:[{id:'one'}],version:1}}};
const selection={ids:new Set(),allMatching:false,total:0,query:null,version:1};
const context={
 state,accountSelection:selection,accountGroupState:{selected:'ungrouped'},URLSearchParams,
 $:selector=>selector==='#account-selection-bar'?null:node(selector.slice(1)),
 api:async path=>{calls.push(path);return {total:2};},
 adminFetch:async path=>{downloads.push(path);return {ok:true,blob:async()=>({})};},
 URL:{createObjectURL:()=> 'blob:fixture',revokeObjectURL(){}},document:{createElement:()=>({click(){}})},setTimeout(){},
 loadList:(...args)=>loads.push(args),toast:message=>toasts.push(message),showDetail:html=>{detailHTML=html;node('account-export-format').value='json';node('account-export-start').disabled=false;},
 renderList(){},updateAccountSelectionUI(){},resetAccountSelection(){selection.version++;selection.allMatching=false;},
 confirmAccountSelection(){},showBulkAccountRouting(){},showBulkAccountEnabled(){},
};
vm.createContext(context);
const between=(a,b)=>{const start=source.indexOf(a),end=source.indexOf(b,start);assert.ok(start>=0&&end>start);return source.slice(start,end);};
vm.runInContext(between('function listParams(','function demoList('),context);
vm.runInContext(between('function accountSelectionPayload(','function confirmAccountSelection('),context);
vm.runInContext(source.match(/^function currentAccountFilter\(\).*$/m)[0],context);
context.initAccountSelectionUI();
const listener=source.match(/if\(kind==='accounts'\)\{for\(const id of \['accounts-route','accounts-plan','accounts-credentials-complete'\][^\r\n]+/);
assert.ok(listener,'new filter must reset selection and reload page one');
vm.runInContext("const kind='accounts';"+listener[0],context);
vm.runInContext(between("$('#accounts-export').addEventListener(","$('#accounts-import').addEventListener("),context);

(async()=>{
 assert.equal(context.listParams('accounts').credentials_complete,'true');
 assert.equal(context.currentAccountFilter().credentials_complete,'true','refresh filtered quota/AT must preserve completeness');
 state.lists.accounts.filters={...context.listParams('accounts')};
 const choose=()=>node('accounts-select-matching').handlers.click({target:node('accounts-select-matching')});
 await choose();
 assert.equal(new URLSearchParams(calls[0].split('?')[1]).get('credentials_complete'),'true');
 assert.equal(selection.allMatching,true);assert.equal(selection.total,2);
 assert.equal(context.accountSelectionPayload().credentials_complete,'true');
 await node('accounts-export').handlers.click();
 await node('account-export-start').onclick({currentTarget:node('account-export-start')});
 assert.equal(new URLSearchParams(downloads[0].split('?')[1]).get('credentials_complete'),'true');

 node('accounts-credentials-complete').value='false';
 node('accounts-credentials-complete').handlers.change();
 assert.equal(selection.allMatching,false,'changing filter must clear previous selection');
 assert.deepEqual(loads.at(-1),['accounts',true]);
 await choose();assert.equal(calls.length,1,'must not select old loaded rows after filter changes');
 assert.ok(toasts.some(s=>s.includes('筛选条件已变化')));
 state.lists.accounts.filters={...context.listParams('accounts')};
 await choose();assert.equal(calls.length,2);
 assert.equal(context.accountSelectionPayload().credentials_complete,'false');
 assert.equal(new URLSearchParams(calls[1].split('?')[1]).get('credentials_complete'),'false');
 await node('accounts-export').handlers.click();
 node('account-export-format').value='credentials_txt';
 await node('account-export-start').onclick({currentTarget:node('account-export-start')});
 assert.equal(new URLSearchParams(downloads[1].split('?')[1]).get('credentials_complete'),'false');
 assert.match(detailHTML,/账密2FA/);
 const select=html.match(/<select id="accounts-credentials-complete"[^>]*>(.*?)<\/select>/)[1];
 assert.deepEqual([...select.matchAll(/value="([^"]*)"/g)].map(m=>m[1]),['','true','false']);
 console.log('PASS: credential completeness query/count/bulk/export propagation, filter changes clear selection, stale-selection protection and three options');
})().catch(error=>{console.error(error);process.exitCode=1;});
