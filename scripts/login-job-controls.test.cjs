const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const source=fs.readFileSync('internal/core/console/app.js','utf8');
const snippets=source.slice(source.indexOf('function isPinnedLoginNotification('),source.indexOf('function orderedNotifications('));
const nodes=new Map(),calls=[],shown=[],toasts=[];
const node=id=>{if(!nodes.has(id))nodes.set(id,{disabled:false,isConnected:true});return nodes.get(id);};
let result,resolve;
const state={connected:true,demo:false,sessionVersion:1};
const context={state,$:selector=>node(selector),escapeHTML:value=>String(value).replaceAll('&','&amp;').replaceAll('"','&quot;').replaceAll('<','&lt;'),
 showDetail:html=>shown.push(html),showJob:job=>shown.push(job),toast:message=>toasts.push(message),refreshJobs:async()=>{},
 api:(path,options)=>{calls.push({path,options});return result||new Promise(yes=>{resolve=yes;});},
};
vm.createContext(context);vm.runInContext(snippets,context);
const job={id:'job-fixture',kind:'password_login',login_control:true};
const buttons=status=>context.loginJobButtons({...job,status});
assert.match(buttons('running'),/暂停任务/);assert.match(buttons('running'),/停止任务/);assert.doesNotMatch(buttons('running'),/继续执行/);
assert.match(buttons('paused'),/继续执行/);assert.match(buttons('paused'),/停止任务/);
assert.doesNotMatch(buttons('pausing'),/暂停任务|继续执行/);assert.match(buttons('pausing'),/停止任务/);
assert.doesNotMatch(buttons('stopping'),/data-login-job-action/);assert.doesNotMatch(buttons('stopped'),/data-login-job-action/);
assert.equal(context.loginJobButtons({...job,status:'running',login_control:false}),'','old jobs must not claim resumability');
for(const status of ['running','pausing','paused','stopping'])assert.equal(context.isPinnedLoginNotification({...job,status}),true);
for(const status of ['completed','stopped','failed'])assert.equal(context.isPinnedLoginNotification({...job,status}),false);
assert.equal(context.isJobExecuting({...job,status:'paused'}),false);assert.equal(context.jobStatusText({...job,status:'stopping'}),'停止中');
assert.ok(!context.loginJobButtons({...job,id:'<script>',status:'running'}).includes('"<script>'));

(async()=>{
 const button=node('#pause');const first=context.submitLoginJobAction(job.id,'pause',button);
 await context.submitLoginJobAction(job.id,'pause',button);assert.equal(calls.length,1,'duplicate click must not issue another control request');
 assert.equal(calls[0].path,'/admin/jobs/job-fixture/pause');assert.equal(calls[0].options.method,'POST');
 resolve({...job,status:'pausing'});await first;assert.equal(button.disabled,false);assert.equal(shown.at(-1).status,'pausing');
 const before=calls.length;context.confirmStopLoginJob(job.id);assert.equal(calls.length,before,'stop must require confirmation');
 assert.match(shown.at(-1),/停止后无法继续/);
 const stop=node('#login-job-confirm-stop');stop.onclick({target:stop});
 assert.equal(calls.at(-1).path,'/admin/jobs/job-fixture/stop');resolve({...job,status:'stopped'});await new Promise(setImmediate);
 context.confirmStopLoginJob(job.id);state.sessionVersion++;node('#login-job-confirm-stop').onclick({target:node('#login-job-confirm-stop')});
 assert.equal(calls.length,before+1,'old session confirmation must not stop a task');
 const pending=context.submitLoginJobAction(job.id,'resume',node('#resume'));state.sessionVersion++;const oldCount=shown.length;resolve({...job,status:'running'});await pending;
 assert.equal(shown.length,oldCount,'stale response must not overwrite the current session');
 state.connected=false;await context.submitLoginJobAction(job.id,'resume',node('#offline'));assert.equal(calls.length,before+2);
 console.log('PASS: pause/resume/stop controls, terminal/legacy states, confirmation, duplicate clicks, paused pinning and session isolation');
})().catch(error=>{console.error(error);process.exitCode=1;});
