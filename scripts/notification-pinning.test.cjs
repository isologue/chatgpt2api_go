const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const source=fs.readFileSync('internal/core/console/app.js','utf8');
const snippets=[
 source.slice(source.indexOf('async function refreshJobs(){'),source.indexOf('function saveNotificationState(){')),
 source.slice(source.indexOf('function isPinnedLoginNotification('),source.indexOf('function renderAccountImportPreview('))
];
assert.ok(snippets.every(s=>s.length>100),'notification implementation must exist');
const nodes=new Map();
function node(id){if(!nodes.has(id))nodes.set(id,{innerHTML:'',textContent:'',disabled:false,dataset:{},open:false,classList:{values:{},toggle(name,value){this.values[name]=value;}}});return nodes.get(id);}
const state={connected:true,demo:false,jobs:[],notificationRead:new Set(),notificationStatuses:{},page:'overview'};
const timers=[],calls=[],details=[];
let apiResult=[],detailResult=null,metricsCalls=0;
const context=vm.createContext({
 state,document:{hidden:false},
 $:selector=>selector==='#job-login-records'||selector==='#job-refresh-list'?null:node(selector),
 count:n=>String(n??0),date:value=>String(value??''),icon:()=>'',escapeHTML:value=>String(value??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;'),
 saveNotificationState(){},resetAccountSelection(){},loadList(){},refreshMetrics(){metricsCalls++;},
 showDetail(html){details.push(html);node('#detail-dialog').open=true;},
 clearTimeout(){},setTimeout(_callback,ms){timers.push(ms);return timers.length;},
 async api(path){calls.push(path);return path==='/admin/jobs?scope=accounts'?{items:apiResult}:detailResult;}
});
vm.runInContext(snippets.join('\n'),context);
const job=(id,kind,status,minute)=>({id,kind,status,created_at:`2026-12-16T10:${String(minute).padStart(2,'0')}:00Z`,updated_at:'2026-12-16T11:30:00Z',total:1997,processed:463,succeeded:459,waiting:4,failed:0});
const login=job('login-old','password_login','running',1),push=job('push-new','push','completed',50),verify=job('verify-new','verify','running',40);
state.jobs=[push,verify,login];
context.renderNotifications();
let html=node('#notification-list').innerHTML;
assert.ok(html.indexOf('账号密码登录')<html.indexOf('账号推送'),'running login must render first');
assert.ok(html.includes('进行中 · 置顶'));
assert.ok(html.includes('463 / 1997')&&html.includes('等待验证 4'),'progress must remain visible');
assert.deepEqual(state.jobs.map(j=>j.id),['push-new','verify-new','login-old'],'rendering must not mutate shared jobs');
context.markAllNotificationsRead();context.renderNotifications();
assert.ok(node('#notification-list').innerHTML.includes('进行中 · 置顶'),'marking read must not unpin running login');
assert.equal(state.notificationRead.has(login.id),false);
assert.equal(state.notificationRead.has(push.id),true);

// 打开刚启动的任务立刻显示置顶，进度更新不能重复插入通知。
state.jobs=[push,verify];context.showJob(login);
assert.equal(state.jobs.filter(j=>j.id===login.id).length,1);
assert.ok(node('#notification-list').innerHTML.indexOf('账号密码登录')<node('#notification-list').innerHTML.indexOf('账号推送'));
context.showJob({...login,processed:1500,succeeded:1496});
assert.equal(state.jobs.filter(j=>j.id===login.id).length,1);
assert.ok(node('#notification-list').innerHTML.includes('1500 / 1997'));

// 成功、失败、中断都解除置顶；等待人工验证不代表整批后台任务仍在执行。
for(const status of ['completed','failed','interrupted','stopped']){
 context.showJob({...login,status,processed:1997,waiting:4});
 html=node('#notification-list').innerHTML;
 assert.ok(!html.includes('置顶'),'terminal login must not stay pinned');
 assert.ok(html.indexOf('账号密码登录')>html.indexOf('账号推送'),'finished login returns to ordinary created-time order');
}
const escaped=job('<img onerror=alert(1)>','password_login','running',2);context.showJob(escaped);
assert.ok(!node('#notification-list').innerHTML.includes('data-notification-job="<img'),'job identifiers must stay escaped');

async function main(){
 // API 列表保留运行中的登录时，前端继续每两秒轮询。
 state.jobs=[login];state.notificationStatuses={[login.id]:'running'};state.notificationRead=new Set();
 node('#detail-dialog').open=false;apiResult=[push,login];
 await context.refreshJobs();
 assert.equal(timers.at(-1),2000);assert.equal(state.jobs.length,2);
 assert.ok(node('#notification-list').innerHTML.includes('进行中 · 置顶'));

 // 结束后恰好被 20 条新通知挤出，已打开的弹窗仍必须取得最终结果。
 state.jobs=[login];state.notificationStatuses={[login.id]:'running'};
 node('#detail-dialog').open=true;node('#detail-content').dataset.jobId=login.id;
 apiResult=Array.from({length:20},(_,i)=>job('push-'+i,'push','completed',i+10));
 detailResult={...login,status:'completed',processed:1997,succeeded:1993,waiting:4};
 await context.refreshJobs();
 assert.ok(calls.includes('/admin/jobs/login-old'),'evicted completed detail must be fetched by ID');
 assert.equal(state.notificationStatuses[login.id],'completed');
 assert.ok(details.at(-1).includes('已完成')&&details.at(-1).includes('1997 / 1997'));
 assert.equal(state.jobs.length,20,'terminal detail fallback must not permanently expand notification history');
 assert.equal(timers.at(-1),10000);

 // 通知红点的原有行为不变：运行中不是完成通知，完成后可重新标为未读。
 node('#detail-dialog').open=false;state.jobs=[login];state.notificationStatuses={[login.id]:'running'};state.notificationRead=new Set([login.id]);
 apiResult=[{...login,status:'completed',processed:1997},push];
 await context.refreshJobs();
 assert.equal(state.notificationRead.has(login.id),false);
 assert.equal(node('#notification-dot').classList.values.hidden,false);
 assert.ok(metricsCalls>0);
 console.log('PASS: active login pinning, live progress, immediate start, no duplicates, read-state independence, terminal unpinning, latest-20 eviction and final detail refresh');
}
main().catch(error=>{console.error(error);process.exitCode=1;});
