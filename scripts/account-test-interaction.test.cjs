const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');

// 轻量 DOM 替身仅验证事件与异步生命周期，不依赖新的前端运行时。
class Element{
 constructor(tag){this.tag=tag;this.children=[];this.nodes=new Map();this.events={};this.value='';this.open=false;this.hidden=false;this.disabled=false;this._text='';}
 setAttribute(key,value){this[key]=value;}
 set innerHTML(html){
  this.html=html;this.nodes.clear();
  for(const match of html.matchAll(/<([\w-]+)\b([^>]*\bid="([^"]+)"[^>]*)>/g)){
   const node=new Element(match[1]);node.id=match[3];node.hidden=/\bhidden\b/.test(match[2]);node.value=/\bvalue="([^"]*)"/.exec(match[2])?.[1]||'';this.nodes.set('#'+node.id,node);
   if(node.tag==='select'){const rest=html.slice(match.index+match[0].length),options=rest.slice(0,rest.indexOf('</select>'));node.innerHTML=options;}
  }
  if(this.tag==='select')this.value=/<option(?:\s+value="([^"]*)")?[^>]*>([^<]*)/.exec(html)?.slice(1).find(v=>v!==undefined)||'';
  if(html.includes('account-test-close'))this.nodes.set('.account-test-close',new Element('button'));
 }
 get innerHTML(){return this.html||'';}
 set textContent(value){this._text=String(value);this.children=[];}
 get textContent(){return this._text+this.children.map(c=>c.textContent||'').join('');}
 querySelector(selector){if(this.nodes.has(selector))return this.nodes.get(selector);for(const node of this.nodes.values()){const found=node.querySelector(selector);if(found)return found;}return null;}
 append(...nodes){this.children.push(...nodes);}
 prepend(...nodes){this.children.unshift(...nodes);}
 replaceChildren(...nodes){this.children=nodes;this.nodes.clear();this._text='';}
 addEventListener(kind,callback){(this.events[kind]??=[]).push(callback);}
 showModal(){this.open=true;}
 close(){if(!this.open)return;this.open=false;queueMicrotask(()=>{for(const fn of this.events.close||[])fn();});}
 click(){this.onclick?.();}
 remove(){this.removed=true;}
}
const deferred=()=>{let resolve,reject;const promise=new Promise((yes,no)=>{resolve=yes;reject=no;});return{promise,resolve,reject};};
const next=()=>new Promise(resolve=>setImmediate(resolve));
const modelFor=kind=>kind==='image'||kind==='edit'?'image-model':kind==='speech'?'gpt-tts':kind==='transcription'?'gpt-transcribe':'text-model';
const options=id=>({account:{id,email:'<unsafe>@test.invalid',route:'web',plan:'plus',group_name:'测试分组'},capabilities:['image','edit','chat','search','speech','transcription'].map(id=>({id,label:id,models:[modelFor(id)],enabled:true,timeout_ms:1000}))});

async function main(){
 const body=new Element('body'),created=[],revoked=[];
 const document={body,createElement:tag=>{const element=new Element(tag);created.push(element);return element;}};
 const blobURL={createObjectURL:()=>{const url='blob:fixture-'+created.length;return url;},revokeObjectURL:url=>revoked.push(url)};
 const URLClass=class extends URL{};URLClass.createObjectURL=blobURL.createObjectURL;URLClass.revokeObjectURL=blobURL.revokeObjectURL;
 const context=vm.createContext({document,location:{origin:'http://localhost'},URL:URLClass,URLSearchParams,AbortController,DOMException,Blob,setTimeout,clearTimeout,setInterval,clearInterval});
 vm.runInContext(fs.readFileSync('internal/core/console/account-test.js','utf8').replaceAll('export function','function'),context);
 let session=1,requests=[],openedLogs=[],fetchImpl=null,apiImpl=async path=>options(path.split('/')[3]);
 const tests=context.installAccountTests({api:(...args)=>apiImpl(...args),adminFetch:(path,opts)=>{requests.push({path,opts});return fetchImpl(path,opts);},escapeHTML:value=>String(value).replaceAll('<','&lt;').replaceAll('>','&gt;'),getSession:()=>session,isConnected:()=>true,openLog:id=>openedLogs.push(id)});
 const dialog=created[0],q=selector=>dialog.querySelector(selector),submit=()=>q('#account-test-form').onsubmit({preventDefault(){}});
 await tests.open('a-one');assert.ok(dialog.open);assert.ok(q('#account-test-content').innerHTML.includes('&lt;unsafe&gt;'));
 q('#account-test-prompt').value='hello';
 const pending=deferred();fetchImpl=()=>pending.promise;
 const first=submit();await submit();assert.equal(requests.length,1);assert.equal(q('#account-test-fields').disabled,true);
 assert.equal(requests[0].path,'/admin/accounts/a-one/test/image');
 pending.resolve(new Response(JSON.stringify({data:[{b64_json:'aGVsbG8='}]}),{headers:{'Content-Type':'application/json','X-Request-ID':'log-test'}}));await first;
 assert.match(q('#account-test-status').textContent,/测试成功.*HTTP 200/);assert.equal(q('#account-test-fields').disabled,false);assert.equal(q('#account-test-log').hidden,false);
 q('#account-test-log').onclick();assert.deepEqual(openedLogs,['log-test']);await next();

 // 快速关闭、再打开时，旧 close 事件不得取消新弹窗；旧请求也不能覆盖新账号。
 await tests.open('a-one');q('#account-test-prompt').value='pending';const stale=deferred();fetchImpl=()=>stale.promise;const oldRun=submit();
 await tests.open('a-two');await next();assert.ok(dialog.open);assert.equal(q('#account-test-kind').value,'image');
 stale.resolve(new Response('{"error":{"message":"旧账号错误"}}',{status:502,headers:{'Content-Type':'application/json'}}));await oldRun;
 assert.equal(q('#account-test-status').textContent,'尚未开始测试');assert.equal(q('#account-test-result').children.length,0);

 // 主动取消会传递 AbortSignal，并恢复可再次提交的按钮。
 q('#account-test-prompt').value='cancel';fetchImpl=(_path,opts)=>new Promise((_yes,no)=>opts.signal.addEventListener('abort',()=>no(new DOMException('cancelled','AbortError')),{once:true}));
 const cancelled=submit();q('#account-test-cancel').onclick();await cancelled;
 assert.ok(requests.at(-1).opts.signal.aborted);assert.match(q('#account-test-status').textContent,/测试已停止/);assert.equal(q('#account-test-submit').disabled,false);

 // MP3 可播放、不自动播放，关闭或退出时回收 Blob。
 q('#account-test-kind').value='speech';q('#account-test-kind').onchange();q('#account-test-prompt').value='你好';fetchImpl=async()=>new Response('audio-bytes',{headers:{'Content-Type':'audio/mpeg'}});
 await submit();const player=q('#account-test-result').children.find(node=>node.tag==='audio');assert.ok(player?.controls);assert.equal(player.autoplay,undefined);
 tests.reset();await next();assert.equal(dialog.open,false);assert.ok(revoked.length>0);

 // 账号选项获取的迟到响应不能覆盖另一个账号；会话变化不能把结果写回。
 const staleMetadata=deferred();apiImpl=path=>path.includes('/old/')?staleMetadata.promise:Promise.resolve(options('new'));
 const oldOpen=tests.open('old');await tests.open('new');staleMetadata.resolve(options('old'));await oldOpen;await next();
 q('#account-test-prompt').value='new';const sessionRun=deferred();fetchImpl=()=>sessionRun.promise;const waiting=submit();session++;tests.reset();sessionRun.resolve(new Response('{}'));await waiting;await next();
 assert.equal(dialog.open,false);assert.equal(dialog.children.length,0);
 console.log('PASS: real event handlers, duplicate clicks, request completion, log link, reopen race, stale account/session, cancellation and audio URL cleanup');
}
main().catch(error=>{console.error(error);process.exitCode=1;});
