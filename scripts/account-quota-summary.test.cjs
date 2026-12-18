const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const source=fs.readFileSync('internal/core/console/account-quota.js','utf8');
const app=fs.readFileSync('internal/core/console/app.js','utf8');
const deferred=()=>{let resolve,reject;const promise=new Promise((yes,no)=>{resolve=yes;reject=no;});return {promise,resolve,reject};};
const makeSummary=(total=100,quota=247.5,known=98,available=80,availableQuota=180,availableKnown=70)=>({total_accounts:total,quota_total:quota,quota_known_accounts:known,quota_unknown_accounts:total-known,available_accounts:available,available_quota_total:availableQuota,available_quota_known_accounts:availableKnown});
function fixture(){
 const nodes=new Map(),calls=[];
 const node=id=>{if(!nodes.has(id))nodes.set(id,{textContent:'',setAttribute(k,v){this[k]=v;}});return nodes.get(id);};
 const context={URLSearchParams,AbortController,AbortSignal};
 vm.createContext(context);vm.runInContext(source.replace('export function installAccountQuotaSummary','function installAccountQuotaSummary'),context);
 let filters={search:'batch',status:'enabled',group_id:'group-one',route:'codex',plan:'pro',credentials_complete:'true',imported_from:'2026-12-01',imported_to:'2026-12-16',sort:'score',order:'desc',cursor:'ignored'},session=1,connected=true;
 const summary=context.installAccountQuotaSummary({
  $:selector=>node(selector.slice(1)),count:String,getSession:()=>session,isConnected:()=>connected,getFilters:()=>filters,
  api:(path,options)=>{const result=deferred();calls.push({path,options,...result});return result.promise;},
 });
 return {summary,calls,node,get filters(){return filters;},set filters(value){filters=value;},logout(){connected=false;session++;summary.reset();}};
}

(async()=>{
 const f=fixture();const loading=f.summary.load(f.filters);
 assert.equal(f.node('account-filter-summary')['aria-busy'],'true');assert.equal(f.node('account-filter-quota').textContent,'—');
 const params=new URLSearchParams(f.calls[0].path.split('?')[1]);
 for(const key of ['status','group_id','route','plan','credentials_complete','imported_from','imported_to'])assert.equal(params.get(key),f.filters[key]);
 assert.equal(params.get('q'),'batch');assert.equal(params.has('sort'),false);assert.equal(params.has('cursor'),false);
 f.calls[0].resolve(makeSummary());await loading;
 assert.equal(f.node('account-filter-total').textContent,'100');assert.equal(f.node('account-filter-quota').textContent,'180');assert.equal(f.node('account-filter-all-quota').textContent,'247.5');assert.equal(f.node('account-filter-unknown').textContent,'2');
 await f.summary.load({...f.filters,cursor:'next-page'});assert.equal(f.calls.length,1,'paging must not aggregate the whole pool again');

 const refresh=f.summary.load(f.filters,{force:true});assert.equal(f.calls.length,2);
 f.calls[1].resolve(makeSummary(100,300,98,80,200,70));await refresh;assert.equal(f.node('account-filter-quota').textContent,'200');assert.equal(f.node('account-filter-all-quota').textContent,'300');
 f.filters={...f.filters,group_id:'group-two'};const old=f.summary.load(f.filters);
 assert.equal(f.node('account-filter-quota').textContent,'—','filter changes must clear stale totals while loading');assert.equal(f.node('account-filter-all-quota').textContent,'—');
 f.filters={...f.filters,group_id:'group-three'};const latest=f.summary.load(f.filters);
 assert.equal(f.calls[2].options.signal.aborted,true,'superseded aggregate must be cancelled');
 f.calls[3].resolve(makeSummary(2,7,2,1,3,1));await latest;
 f.calls[2].resolve(makeSummary(999,999,999));await old;
 assert.equal(f.node('account-filter-total').textContent,'2');assert.equal(f.node('account-filter-quota').textContent,'3','old request must not overwrite the new filter totals');assert.equal(f.node('account-filter-all-quota').textContent,'7');

 const allUnknown=f.summary.load(f.filters,{force:true});f.calls.at(-1).resolve(makeSummary(3,0,0,2,0,0));await allUnknown;
 assert.equal(f.node('account-filter-quota').textContent,'—','unknown available quota is not real zero');assert.equal(f.node('account-filter-all-quota').textContent,'—','unknown total quota is not real zero');assert.equal(f.node('account-filter-unknown').textContent,'3');
 const empty=f.summary.load(f.filters,{force:true});f.calls.at(-1).resolve(makeSummary(0,0,0,0,0,0));await empty;
 assert.equal(f.node('account-filter-quota').textContent,'0');assert.equal(f.node('account-filter-all-quota').textContent,'0');assert.equal(f.node('account-filter-total').textContent,'0');
 const unavailable=f.summary.load(f.filters,{force:true});f.calls.at(-1).resolve(makeSummary(3,12,3,0,0,0));await unavailable;
 assert.equal(f.node('account-filter-quota').textContent,'0','no available accounts means a true zero');assert.equal(f.node('account-filter-all-quota').textContent,'12');
 const failure=f.summary.load(f.filters,{force:true});f.calls.at(-1).reject(new Error('fixture database timeout'));await failure;
 assert.match(f.node('account-filter-summary-status').textContent,/统计失败/);assert.equal(f.node('account-filter-quota').textContent,'—');assert.equal(f.node('account-filter-all-quota').textContent,'—');
 const malformed=f.summary.load(f.filters);f.calls.at(-1).resolve({...makeSummary(),quota_total:'<script>bad</script>'});await malformed;
 assert.match(f.node('account-filter-summary-status').textContent,/统计失败/);
 const logout=f.summary.load(f.filters);const pending=f.calls.at(-1);f.logout();assert.equal(pending.options.signal.aborted,true);
 pending.resolve(makeSummary());await logout;assert.equal(f.node('account-filter-total').textContent,'—');assert.equal(f.node('account-filter-summary-status').textContent,'登录后统计');

 // The actual list loader must finish even if the independent summary is still pending.
 const body={innerHTML:''};let listed=false,summaryStarted=false;
 const context={
  state:{connected:true,demo:false,lists:{accounts:{page:0,version:0,cursors:[''],items:[]}}},
  accountQuotaSummary:{load(){summaryStarted=true;return new Promise(()=>{});}},
  $:()=>body,updatePagination(){},loadAccountGroups:async()=>{},listParams:()=>({search:'batch'}),URLSearchParams,
  api:async()=>({items:[{id:'fixture'}],next_cursor:''}),renderList(){listed=true;},tableColspan:()=>14,
 };
 vm.createContext(context);vm.runInContext(app.slice(app.indexOf('async function loadList('),app.indexOf('function tableColspan(')),context);
 await context.loadList('accounts',true);assert.equal(summaryStarted,true);assert.equal(listed,true,'slow aggregates must not block listing');
 assert.ok(app.includes('accountQuotaSummary.reset();'),'logout/list reset must clear aggregate state');
 console.log('PASS: filtered whole-pool quota totals, unknown/zero/empty cases, paging reuse, forced refresh, cancellation, stale/session isolation and nonblocking list loading');
})().catch(error=>{console.error(error);process.exitCode=1;});
