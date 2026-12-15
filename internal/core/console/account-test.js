// 账号测试独立于公共调用密钥，仍使用管理员会话与正常服务端执行链路。
export function buildAccountTestBody(kind, values) {
 const model=values.model.trim(),prompt=values.prompt.trim();
 if(!model)throw new Error('请选择模型。');
 if(kind==='transcription'){
  if(!values.source.trim())throw new Error('请填写可访问的音频 HTTP(S) 地址。');
  return {model,file_url:values.source.trim(),response_format:'json'};
 }
 if(!prompt)throw new Error(kind==='speech'?'请输入需要朗读的文字。':'请输入提示词或测试内容。');
 if(kind==='speech')return {model,input:prompt,voice:values.voice,response_format:'mp3'};
 if(kind==='chat')return {model,messages:[{role:'user',content:prompt}],stream:false};
 if(kind==='search')return {model,prompt,stream:false};
 const body={model,prompt,n:1,size:values.size.trim()||'auto',response_format:values.format,async:false};
 if(kind==='edit'){
  const images=values.source.split(/\r?\n/).map(s=>s.trim()).filter(Boolean);
  if(!images.length)throw new Error('请填写至少一张参考图的 HTTP(S) 地址或 Data URL，每行一张。');
  body.images=images.map(image_url=>({image_url}));
 }
 return body;
}

export function accountTestJSONPreview(value) {
 return JSON.stringify(value,(_key,item)=>typeof item==='string'&&item.length>800?item.slice(0,800)+'…（共 '+item.length+' 字符，下载完整响应查看）':item,2);
}

export function safeAccountTestURL(value, origin) {
 try{const u=new URL(value,origin);return ['http:','https:'].includes(u.protocol)&&!u.username&&!u.password?u.href:'';}catch{return '';}
}

export function installAccountTests({api,adminFetch,escapeHTML,getSession,isConnected,openLog}) {
 const dialog=document.createElement('dialog');
 dialog.id='account-test-dialog';dialog.className='modal detail-modal account-test-modal';
 dialog.setAttribute('aria-labelledby','account-test-title');document.body.append(dialog);
 const query=selector=>dialog.querySelector(selector);
 let version=0,controller=null,timer=null,urls=[],busy=false,currentAccount='',info=null;
 const releaseURLs=()=>{for(const url of urls)URL.revokeObjectURL(url);urls=[];};
 const cancel=()=>{controller?.abort();controller=null;clearInterval(timer);};
 const reset=()=>{version++;cancel();busy=false;releaseURLs();if(dialog.open)dialog.close();dialog.replaceChildren();};
 dialog.addEventListener('close',()=>{if(dialog.open)return;version++;cancel();busy=false;releaseURLs();});
 const makeURL=blob=>{const url=URL.createObjectURL(blob);urls.push(url);return url;};
 const download=(blob,name)=>{const link=document.createElement('a');link.href=makeURL(blob);link.download=name;link.click();};
 const values=()=>({model:query('#account-test-model').value,prompt:query('#account-test-prompt').value,source:query('#account-test-source').value,size:query('#account-test-size').value,format:query('#account-test-format').value,voice:query('#account-test-voice').value});
 const selected=()=>info.capabilities.find(item=>item.id===query('#account-test-kind').value);
 const updateRequest=()=>{
  try{query('#account-test-request').textContent=accountTestJSONPreview(buildAccountTestBody(selected().id,values()));}
  catch(error){query('#account-test-request').textContent=error.message;}
 };
 function updateFields(){
  const item=selected(),kind=item.id,image=kind==='image'||kind==='edit';
  query('#account-test-model').innerHTML=item.models.map(m=>`<option value="${escapeHTML(m)}">${escapeHTML(m)}</option>`).join('');
  query('#account-test-image-fields').hidden=!image;
  query('#account-test-voice-field').hidden=kind!=='speech';
  query('#account-test-source-field').hidden=kind!=='edit'&&kind!=='transcription';
  query('#account-test-prompt-field').hidden=kind==='transcription';
  query('#account-test-prompt-label').textContent=kind==='speech'?'朗读文字':kind==='chat'||kind==='search'?'测试内容':'提示词';
  query('#account-test-source-label').textContent=kind==='transcription'?'音频 URL':'参考图（每行一张）';
  query('#account-test-source').placeholder=kind==='transcription'?'https://example.com/sample.mp3':'HTTP(S) 图片地址或 data:image/...;base64,...，每行一张';
  query('#account-test-hint').textContent=item.enabled?`单次预算 ${Math.round(item.timeout_ms/1000)} 秒；${kind==='speech'?'返回 MP3，可直接试听。':kind==='transcription'?'通过系统代理配置下载音频后交给上游转写。':image?'每次只生成 1 张；返回格式仍服从系统设置。':'返回完整的非流式文本结果。'}`:item.reason;
  query('#account-test-submit').disabled=!item.enabled;
  query('#account-test-error').textContent='';
  releaseURLs();query('#account-test-result').replaceChildren();query('#account-test-log').hidden=true;query('#account-test-status').textContent='尚未开始测试';
  updateRequest();
 }
 function addLink(host,href,label,filename){
  const link=document.createElement('a');link.className='button small-button';link.href=href;link.textContent=label;
  if(filename)link.download=filename;else{link.target='_blank';link.rel='noopener noreferrer';}
  host.append(link);return link;
 }
 async function showResult(response,item,requestID,run,session){
  const result=query('#account-test-result');result.replaceChildren();
  const media=response.headers.get('Content-Type')||'';
  if(response.ok&&item.id==='speech'&&media.startsWith('audio/')){
   const blob=await response.blob();if(run!==version||session!==getSession())return;
   const url=makeURL(blob),audio=document.createElement('audio');audio.controls=true;audio.preload='metadata';audio.src=url;
   result.append(audio);addLink(result,url,'下载 MP3','account-test.mp3');return;
  }
  const raw=await response.text();if(run!==version||session!==getSession())return;
  let data;try{data=JSON.parse(raw);}catch{data=null;}
  if(!response.ok){
   const error=document.createElement('div');error.className='detail-error';error.textContent=data?.error?.message||`请求失败（HTTP ${response.status}）`;
   if(data?.error?.code)error.textContent+='\n'+data.error.code;result.append(error);
  }else if(item.id==='image'||item.id==='edit'){
   const outputs=Array.isArray(data?.data)?data.data:[];
   for(const image of outputs){
    const preview=document.createElement('div');preview.className='account-test-image';result.append(preview);
    let src='';
    if(image.b64_json)src='data:image/png;base64,'+image.b64_json;
    const href=image.url?safeAccountTestURL(image.url,location.origin):'';
    if(href){
     const u=new URL(href);if(u.origin===location.origin&&u.pathname.startsWith('/images/'))src=u.pathname;
     addLink(preview,href,'打开返回的图片 URL');
    }
    if(!src&&requestID){
     try{
      const index=await api('/admin/images?'+new URLSearchParams({q:requestID,limit:'1'}));
      if(run!==version||session!==getSession())return;
      const local=index.items?.find(v=>v.request_id===requestID);
      if(local)src='/images/'+encodeURIComponent(local.name);
     }catch{/* 图床链接仍可用时，预览查询失败不改变测试结果。 */}
    }
    if(src){
     const img=document.createElement('img');img.alt='当前账号生成的测试图片';img.decoding='async';img.src=src;
     img.onerror=()=>{img.remove();const note=document.createElement('p');note.className='small muted';note.textContent='图片预览加载失败，可打开返回的 URL 或下载完整响应检查。';preview.prepend(note);};
     preview.prepend(img);
    }
   }
  }else if(response.ok){
   const text=data?.choices?.[0]?.message?.content??data?.text??data?.output_text;
   if(typeof text==='string'){const pre=document.createElement('pre');pre.className='account-test-text';pre.textContent=text;result.append(pre);}
  }
  const details=document.createElement('details'),summary=document.createElement('summary'),pre=document.createElement('pre');
  summary.textContent='查看响应 JSON / 原文（长值默认缩略）';pre.textContent=data?accountTestJSONPreview(data):raw.slice(0,12000);details.append(summary,pre);result.append(details);
  const button=document.createElement('button');button.type='button';button.className='text-button';button.textContent='下载完整响应';button.onclick=()=>download(new Blob([raw],{type:media||'text/plain'}),'account-test-response.'+(data?'json':'txt'));result.append(button);
 }
 async function submit(event){
  event.preventDefault();if(busy||!isConnected())return;
  const item=selected();let body;
  try{body=buildAccountTestBody(item.id,values());}catch(error){query('#account-test-error').textContent=error.message;return;}
  if(!item.enabled)return;
  busy=true;releaseURLs();query('#account-test-result').replaceChildren();query('#account-test-error').textContent='';query('#account-test-log').hidden=true;
  query('#account-test-fields').disabled=true;query('#account-test-submit').disabled=true;query('#account-test-cancel').hidden=false;
  const run=++version,session=getSession(),started=Date.now();controller=new AbortController();const signal=controller.signal;
  const update=()=>{query('#account-test-status').textContent=`正在使用当前账号测试${item.label} · 已用 ${Math.floor((Date.now()-started)/1000)} 秒 · 不切号`;};update();timer=setInterval(update,1000);
  const requestController=controller;
  const timeout=setTimeout(()=>requestController.abort(new DOMException('测试达到等待上限','TimeoutError')),item.timeout_ms+15000);
  try{
   const response=await adminFetch('/admin/accounts/'+encodeURIComponent(currentAccount)+'/test/'+item.id,{method:'POST',body:JSON.stringify(body),signal});
   if(run!==version||session!==getSession())return;
   const requestID=response.headers.get('X-Request-ID');
   await showResult(response,item,requestID,run,session);
   if(run!==version||session!==getSession())return;
   query('#account-test-status').textContent=`${response.ok?'测试成功':'测试失败'} · HTTP ${response.status} · 耗时 ${((Date.now()-started)/1000).toFixed(2)} 秒`;
   if(requestID){const link=query('#account-test-log');link.hidden=false;link.textContent='查看本次调用日志';link.onclick=()=>{dialog.close();openLog(requestID);};}
  }catch(error){
   if(run!==version||session!==getSession())return;
   query('#account-test-status').textContent=`${signal.aborted?'测试已停止':'请求未完成'} · 耗时 ${((Date.now()-started)/1000).toFixed(2)} 秒`;
   query('#account-test-error').textContent=signal.aborted?'已取消本地等待并通知服务端停止；已提交上游的生成可能仍消耗额度。':error.message;
  }finally{
   clearTimeout(timeout);
   if(run===version){clearInterval(timer);controller=null;busy=false;query('#account-test-fields').disabled=false;query('#account-test-submit').disabled=!selected().enabled;query('#account-test-cancel').hidden=true;}
  }
 }
 async function open(id){
  reset();if(!isConnected())return;
  const run=++version,session=getSession();currentAccount=id;
  dialog.innerHTML='<div class="modal-heading"><span class="eyebrow">ACCOUNT CAPABILITY TEST</span><button type="button" class="icon-button account-test-close" aria-label="关闭能力测试">'+
   '<svg class="icon" aria-hidden="true"><use href="#i-close"/></svg></button></div><h2 id="account-test-title">账号能力测试</h2><div id="account-test-content"><p role="status">正在读取账号与模型配置…</p></div>';
  query('.account-test-close').onclick=()=>dialog.close();dialog.showModal();
  try{
   const loaded=await api('/admin/accounts/'+encodeURIComponent(id)+'/test');
   if(run!==version||session!==getSession())return;
   info=loaded;
   const a=info.account;
   query('#account-test-content').innerHTML=`<p class="account-test-identity">${escapeHTML(a.email||a.id)}<span class="badge neutral">${escapeHTML(a.route.toUpperCase())} / ${escapeHTML(a.plan)}</span></p><p class="small muted">所在分组：${escapeHTML(a.group_name||'未分组')}</p><div class="account-test-notice">固定使用此账号，不自动切号。测试会消耗真实额度，占用正常槽位并计入调用日志、账号统计和评分；沿用系统代理、模型映射与校验策略。关闭此窗口会取消等待。</div><form id="account-test-form"><fieldset id="account-test-fields"><div class="account-test-fields"><label>测试能力<select id="account-test-kind">${info.capabilities.map(c=>`<option value="${escapeHTML(c.id)}">${escapeHTML(c.label)}${c.enabled?'':'（不可用）'}</option>`).join('')}</select></label><label>模型<select id="account-test-model"></select></label></div><div id="account-test-prompt-field"><label for="account-test-prompt" id="account-test-prompt-label">提示词</label><textarea id="account-test-prompt" rows="4" placeholder="填写要测试的提示词、对话内容或朗读文字"></textarea></div><div id="account-test-source-field" hidden><label for="account-test-source" id="account-test-source-label">参考图</label><textarea id="account-test-source" rows="3" spellcheck="false"></textarea></div><div id="account-test-image-fields" class="account-test-fields"><label>输出尺寸<input id="account-test-size" value="1024x1024" placeholder="1024x1024 或 auto"></label><label>返回格式<select id="account-test-format"><option value="url">URL</option><option value="b64_json">Base64</option></select></label></div><label id="account-test-voice-field" hidden>音色<select id="account-test-voice">${['cove','alloy','juniper','maple','breeze','orbit','glimmer','ember','fathom','vale','ash','coral','echo','fable','onyx','nova','sage','shimmer'].map(v=>`<option>${v}</option>`).join('')}</select></label><p class="small muted" id="account-test-hint"></p><details class="account-test-request"><summary>查看将发送的请求 JSON</summary><pre id="account-test-request"></pre></details></fieldset><div class="account-test-actions"><button type="submit" class="button primary" id="account-test-submit">开始测试</button><button type="button" class="button" id="account-test-cancel" hidden>取消测试</button><button type="button" class="text-button" id="account-test-log" hidden>查看本次调用日志</button></div></form><p id="account-test-status" class="small muted" role="status" aria-live="polite">尚未开始测试</p><div id="account-test-error" class="form-error" role="alert"></div><section id="account-test-result" aria-label="测试结果"></section>`;
   query('#account-test-kind').onchange=updateFields;
   query('#account-test-form').oninput=updateRequest;query('#account-test-form').onsubmit=submit;query('#account-test-cancel').onclick=cancel;
   const first=info.capabilities.find(c=>c.enabled);if(first)query('#account-test-kind').value=first.id;updateFields();
  }catch(error){if(run===version&&session===getSession())query('#account-test-content').textContent='读取失败：'+error.message;}
 }
 return {open,reset};
}
