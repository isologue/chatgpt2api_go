const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const source=fs.readFileSync('internal/core/console/app.js','utf8');
const start=source.indexOf('function initAccountSortUI(){');
const end=source.indexOf('\ninitAccountSortUI();',start);
assert.ok(start>=0&&end>start,'sort initializer must be present');
const snippet=source.slice(start,end);
const buttons=['score','verified_at','imported_at'].map(field=>({dataset:{accountSort:field},attributes:{},children:[{textContent:''}],setAttribute(key,value){this.attributes[key]=value;},querySelector(){return this.children[0];},addEventListener(_event,handler){this.onclick=handler;}}));
const state={accountSort:{field:'',order:''}};
const loads=[];
const context={state,$$:()=>buttons,loadList:(...args)=>loads.push(args)};
vm.createContext(context);vm.runInContext(`${snippet};initAccountSortUI();`,context);
for(const button of buttons){button.onclick();assert.equal(state.accountSort.field,button.dataset.accountSort);assert.equal(state.accountSort.order,'asc');button.onclick();assert.equal(state.accountSort.order,'desc');button.onclick();assert.equal(state.accountSort.field,'');assert.equal(state.accountSort.order,'');assert.equal(button.attributes['aria-sort'],'none');}
assert.equal(loads.length,9);assert.ok(loads.every(([kind,reset])=>kind==='accounts'&&reset));
const paramsSource=source.slice(source.indexOf('function listParams('),source.indexOf('function demoList('));
assert.ok(paramsSource.includes('sort:state.accountSort.field,order:state.accountSort.order'),'sort and direction must reach account API query');
console.log('PASS: three account sort controls cycle default/ascending/descending and reload from page one');
