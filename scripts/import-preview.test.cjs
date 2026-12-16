// Exercise the real import UI functions with a small deterministic DOM harness.
// No server credentials, browser sessions, accounts or external requests used.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, '../internal/core/console/app.js'), 'utf8');
const snippet = source.slice(source.indexOf('function renderAccountImportPreview('), source.indexOf('async function showPasswordLoginRecords('));
function fixture(responder) {
  const nodes = new Map(), calls = [], jobs = [], timers = new Map();
  let timerID = 0;
  const node = id => {
    if (!nodes.has(id)) nodes.set(id, {id, isConnected:true, value:'', files:[], textContent:'', innerHTML:'', disabled:false, open:true, classList:{toggle(){}}, reportValidity:()=>true, reset(){}});
    return nodes.get(id);
  };
  const context = {
    console, Blob, URLSearchParams,
    state:{connected:true,demo:false,sessionVersion:1,settings:[]},
    accountGroupState:{items:[],selected:'ungrouped'},
    $: selector => node(selector.slice(1)),
    count: n => String(n), escapeHTML:s=>String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])),
    loadAccountGroups:async()=>{}, accountGroupOptions:()=>'<option value="ungrouped">未分组</option>',
    showAccountAuthorization(){},showPasswordLoginRecords(){},toast(){},refreshJobs:async()=>{},loadList:async()=>{},
    showDetail(html){
      for(const n of nodes.values())if(n.id!=='detail-dialog')n.isConnected=false;
      for(const match of html.matchAll(/id="([^"]+)"/g)){
        nodes.delete(match[1]);node(match[1]);
      }
      node('detail-dialog').open=true;
      if(html.includes('id="password-mode"')){node('password-mode').value='single';node('password-route').value='codex';node('password-group').value='ungrouped';node('password-concurrency').value=html.match(/id="password-concurrency"[^>]*value="([^"]+)"/)[1];node('password-timeout').value='180';}
      else{node('import-route').value='auto';node('import-group').value='ungrouped';}
    },
    showJob(job){jobs.push(job);},
    setTimeout(fn){const id=++timerID;timers.set(id,fn);return id;},clearTimeout(id){timers.delete(id);},
    api:async(url,options)=>{calls.push({url,...options});return responder(url,options);},
  };
  vm.createContext(context);vm.runInContext(snippet,context);
  return {context,node,calls,jobs,async flush(){const list=[...timers.values()];timers.clear();for(const f of list)f();for(let i=0;i<12;i++)await new Promise(setImmediate);}};
}
const summary=(route='codex',total=2,invalid=0)=>({total,valid:total-invalid,invalid,routes:{web:route==='web'?total-invalid:0,codex:route==='codex'?total-invalid:0},formats:{'账号 JSON':total},suggested_route:route,errors:[]});
(async()=>{
  const f=fixture(async url=>url.endsWith('/preview')?summary():{id:'job-fixture'});
  await f.context.showImport();assert.equal(f.node('import-submit').disabled,true);
  const file=new Blob(['[{"type":"codex","access_token":"fixture"}]']);file.name='accounts.json';
  f.node('import-file').files=[file];f.node('import-file').onchange({target:f.node('import-file')});await f.flush();
  assert.equal(f.node('import-route').value,'codex');assert.equal(f.node('import-submit').disabled,false);
  assert.match(f.node('import-preview').innerHTML,/识别 <b>2<\/b> 个账号/);
  assert.equal(f.calls[0].body,file,'file preview must not copy/parse the whole file in JS');
  f.node('import-route').value='web';f.node('import-route').onchange();await f.node('import-submit').onclick();
  const imported=f.calls.find(c=>c.url.startsWith('/admin/accounts/import?'));
  assert.equal(new URLSearchParams(imported.url.split('?')[1]).get('route'),'web');assert.equal(imported.body,file);
  assert.equal(f.jobs.length,1);

  let reply;
  const stale=fixture(()=>new Promise(resolve=>{reply=resolve;}));await stale.context.showImport();
  stale.node('import-data').value='first';stale.node('import-data').oninput();await stale.flush();
  stale.node('import-data').value='second';stale.node('import-data').oninput();await stale.flush();
  stale.node('import-route').value='web';stale.node('import-route').onchange();
  reply(summary('codex',1));await stale.flush();
  assert.equal(stale.node('import-route').value,'web','stale preview must not overwrite manual selection');
  assert.equal(stale.node('import-submit').disabled,true,'stale preview must not allow submit');
  reply(summary('codex',3));await stale.flush();
  assert.equal(stale.node('import-route').value,'web');assert.equal(stale.node('import-submit').disabled,false);
  assert.match(stale.node('import-preview').innerHTML,/识别 <b>3<\/b> 个账号/);

  const mixed=fixture(async()=>({...summary('auto',2),routes:{web:1,codex:1}}));await mixed.context.showImport();
  mixed.node('import-data').value='mixed';mixed.node('import-data').oninput();await mixed.flush();
  assert.equal(mixed.node('import-route').value,'auto');

  const p=fixture(async url=>url.endsWith('/preview')?summary('web',2):{id:'password-fixture'});
  p.context.state.settings=[{key:'CORE_VERIFY_CONCURRENCY',value:50}];
  await p.context.showPasswordLogin();
  assert.equal(p.node('password-concurrency').value,'3','login defaults must not inherit verification concurrency');
  p.node('password-concurrency').value='5';
  p.node('password-mode').value='batch';p.node('password-mode').onchange();
  const txt=new Blob(['first@example.invalid----password\nsecond@example.invalid----password']);txt.name='accounts.txt';
  p.node('password-file').files=[txt];p.node('password-file').onchange();p.node('password-route').value='web';p.node('password-route').onchange();await p.flush();
  assert.equal(p.node('password-submit').disabled,false);assert.match(p.node('password-preview').innerHTML,/识别 <b>2<\/b> 个账号/);
  assert.equal(p.calls.length,1,'preview must not start background login');
  assert.equal(JSON.parse(p.calls[0].body).route,'web');
  await p.node('password-login-form').onsubmit({preventDefault(){}});
  const login=p.calls.find(c=>c.url==='/admin/accounts/password-login');
  assert.equal(JSON.parse(login.body).accounts_text,await txt.text());assert.equal(JSON.parse(login.body).route,'web');
  assert.equal(JSON.parse(login.body).concurrency,5,'explicit login concurrency must be preserved');

  const bad=fixture(async()=>summary('web',2,1));await bad.context.showPasswordLogin();
  bad.node('password-email').value='user@example.invalid';bad.node('password-value').value='password';bad.node('password-value').oninput();await bad.flush();
  assert.equal(bad.node('password-submit').disabled,true,'partial password batch cannot start login');
  const target={innerHTML:''};bad.context.renderAccountImportPreview(target,{...summary(),errors:[{index:1,message:'<script>fixture</script>'}]});
  assert.ok(!target.innerHTML.includes('<script>'));assert.ok(target.innerHTML.includes('&lt;script&gt;'));
  console.log('PASS: JSON auto-detect/manual override, mixed routes, exact file submission, stale previews, TXT counts, read-only preview, invalid-login gating, escaped errors');
})().catch(error=>{console.error(error);process.exitCode=1;});
