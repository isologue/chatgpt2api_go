import {installAccountTests} from './account-test.js';
import {installAccountQuotaSummary} from './account-quota.js';

const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => [...root.querySelectorAll(selector)];
const escapeHTML = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const icon = name => `<svg class="icon" aria-hidden="true"><use href="#i-${name}"/></svg>`;
const count = n => Number.isFinite(Number(n)) ? Number(n).toLocaleString('zh-CN') : '—';
const bytes = n => n == null ? '—' : n >= 1073741824 ? `${(n / 1073741824).toFixed(2)} GiB` : `${(n / 1048576).toFixed(1)} MiB`;
const date = value => !value || !Number.isFinite(new Date(value).getTime()) || new Date(value).getFullYear() < 2000 ? '—' : new Intl.DateTimeFormat('zh-CN', {timeZone:'Asia/Shanghai',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false}).format(new Date(value));
const importDate = value => new Intl.DateTimeFormat('zh-CN', {timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false}).format(new Date(value));
const duration = ms => ms == null ? '—' : ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(2)} s`;
const titles = {overview:'运行概览',accounts:'账号池',logs:'调用日志',images:'图片管理',settings:'系统设置'};
const groups = {models:["模型列表","手动拉取上游目录，管理公开名称与实际调用模型。"],proxy:['代理设置','统一配置上游连接方式，支持批量代理与连通测试。'],textfiles:['聊天与文件生成','独立并发与预算，共享账号槽位及下载资源。'],webdav:['WebDAV 图床','图片生成后上传至 WebDAV，并返回公开访问地址。'],concurrency:['图片生成并发','从任务执行、图片下载到解码和返回，分别控制。'],accounts:['账号校验','控制账号校验速度，以及可用性信息的复用时间。'],timeouts:['超时与重试','明确等待边界，兼顾成功率与请求耗时。'],output:['结果与存储','控制结果返回、图片大小和数据库连接占用。'],access:['访问与密钥','保持管理员登录，管理用于图片接口的调用密钥。']};
const notificationStorageKey='core-admin-notifications-v1';
const savedNotifications=(()=>{try{return JSON.parse(localStorage.getItem(notificationStorageKey)||'{}');}catch{return {};}})();
const state = {page:'overview',accountSort:{field:'',order:''},group:'concurrency',demo:false,connected:false,sessionVersion:0,metrics:null,settings:[],limits:[],draft:{},saved:'',samples:[],fetching:false,timer:null,toastTimer:null,jobs:[],notificationRead:new Set(savedNotifications.read||[]),notificationStatuses:savedNotifications.statuses||{},lists:{accounts:{cursors:[''],page:0,next:'',items:[],version:0,filters:null},logs:{cursors:[''],page:0,next:'',items:[],total:null,version:0}}};
let accountOAuthDraft=null;
const accountGroupState={items:[],selected:'',loaded:false,total:0};
const accountSelection={ids:new Set(),allMatching:false,query:null,total:0,version:0};
let activeRequestDetail=null;
const accountTests=installAccountTests({api,adminFetch,escapeHTML,getSession:()=>state.sessionVersion,isConnected:()=>state.connected,openLog:requestDetail});
const accountQuotaSummary=installAccountQuotaSummary({api,$,count,getSession:()=>state.sessionVersion,isConnected:()=>state.connected&&!state.demo,getFilters:()=>listParams('accounts')});


const storageState={version:0,busy:false,policies:{},jobs:{},timer:null};
const imageState={cursors:[''],page:0,next:'',version:0};
let resultsVersion=0,resultsKey='',resultsAt=0,resultsBusy=false;

async function adminFetch(path,options={}) {
 const version=state.sessionVersion;
 const response=await fetch(path,{...options,headers:{'Content-Type':'application/json',...options.headers},credentials:'same-origin',cache:'no-store',signal:options.signal||AbortSignal.timeout(options.timeout||15000)});
 if(version!==state.sessionVersion)throw new Error('登录状态已变化，请重试。');
 if(response.status===401&&state.connected&&!(path==='/admin/session'&&options.method==='POST'))expireSession('登录已失效，可能已在其他浏览器登录，请重新登录。');
 return response;
}
async function api(path,options={}) {
 const response=await adminFetch(path,options);
 let data;try{data=await response.json();}catch{throw new Error(`服务返回了无法解析的响应（${response.status}）`);}
 if(!response.ok){const error=new Error(data.error?.message||`请求失败（${response.status}）`);error.code=response.status;throw error;}
 return data;
}

function toast(message) {
  $('#toast').textContent = message; $('#toast').classList.remove('hidden');
  clearTimeout(state.toastTimer); state.toastTimer = setTimeout(() => $('#toast').classList.add('hidden'), 3500);
}
function setText(id,text) { $(`#${id}`).textContent = text; }
function showConnection(){
 if(state.connected){showDetail('<h2>管理员已登录</h2><p>刷新页面会保持登录。在其他浏览器登录后，此处的会话会失效。</p><button class="button" id="manage-access">访问与密钥</button><button class="button" id="session-logout">退出登录</button>','ADMIN SESSION');$('#manage-access').onclick=()=>{$('#detail-dialog').close();navigate('settings');selectGroup('access');};$('#session-logout').onclick=logoutAdmin;return;}
 document.body.classList.add('auth-required');
 $('#connect-error').textContent='';if(!$('#connect-dialog').open)$('#connect-dialog').showModal();
}
function updateConnectionUI(error = '') {
  const active = Boolean(state.connected || state.demo);
  document.body.classList.toggle('connected',active && !error);
  $('#mode-badge').textContent = error ? '连接异常' : state.demo ? '界面演示' : state.connected ? '实时连接' : '尚未连接';
  $('#mode-badge').className = `badge ${error ? 'failed' : state.demo ? 'safety' : state.connected ? 'success' : 'neutral'}`;
  setText('service-state',error ? '连接中断 · 正在显示上次数据' : state.demo ? '界面演示 · 示例数据' : state.connected ? '服务已连接' : '等待连接服务');
  setText('footer-state',error ? '采样失败' : state.demo ? '示例数据' : state.connected ? '服务已连接' : '未连接服务');
  $('#footer-dot').style.background = error ? 'var(--coral)' : active ? 'var(--mint)' : '#acafa5';
  $('#connection-error').classList.toggle('hidden',!error);
  $('#connection-error').textContent=error;
  $('#notification-area').classList.toggle('hidden',!state.connected);
}
function navigate(page, updateURL = true) {
  if (!titles[page]) page = 'overview';
  state.page = page;
  $$('.page').forEach(el => el.classList.toggle('hidden',el.id !== `page-${page}`));
  $$('.nav-item').forEach(el => {const current=el.dataset.page === page;el.classList.toggle('active',current);if(current)el.setAttribute('aria-current','page');else el.removeAttribute('aria-current');});
  setText('breadcrumb-page',titles[page]); document.title = `${titles[page]} · Image Core`;
  if(updateURL && location.hash !== `#${page}`) history.replaceState(null,'',`#${page}`);
  if(page === 'accounts' || page === 'logs') loadList(page);
 if(page==='logs')loadKeyFilters();
  if(page === 'settings') renderSettings();
 if(page==='images')loadImages();
 clearTimeout(storageState.timer);if(page==='images'||page==='logs')loadStorage(true);
}
function metricSnapshot() {
  const tick=Math.floor(Date.now()/5000);
  return {succeeded:2496,failed:4,safety_rejected:18,active_requests:328+Math.round(Math.sin(tick)*22),queued_requests:16,worker_limit:1000,queue_limit:1000,persistence_errors:0,account_pool:{total_accounts:1269,enabled_accounts:1246,disabled_accounts:23,used_slots:328,available_slots:918,total_slots:1246},runtime:{heap_alloc_bytes:457179136,goroutines:1832},log_active:1,log_queue_waiting:6,log_queue_limit:2048,log_queue_full:0,log_writers:2,thumbnails:{active:1,waiting:3,limit:1},upstream:{pow_active:2,pow_waiting:4,pow_limit:4,download_active:73,download_waiting:24,download_limit:100,validation_active:6,validation_waiting:2,validation_limit:10,verification_active:8,verification_limit:50,download_bytes:6786048328}};
}
function renderMetrics(m) {
  const p=m.account_pool||{},u=m.upstream||{},r=m.runtime||{},t=m.thumbnails||{},d=m.webdav||{};

  const total=Number(m.succeeded||0)+Number(m.failed||0),rate=total ? (100*m.succeeded/total).toFixed(2) : '—';

  $('#stat-active').innerHTML=`${count(m.active_requests)}<small>/ ${count(m.worker_limit)}</small>`;
  setText('stat-queued',`等待 ${count(m.queued_requests)}`);
  $('#hero-active').innerHTML=`${count(m.active_requests)}<small> 个任务</small>`;$('#hero-slots').innerHTML=`${count(p.available_slots)}<small> 个</small>`;
  [['pool-enabled',p.enabled_accounts],['pool-disabled',p.disabled_accounts],['pool-used',p.used_slots],['pool-free',p.available_slots]].forEach(([id,value])=>setText(id,count(value)));
  setText('runtime-heap',bytes(r.heap_alloc_bytes));setText('runtime-go',count(r.goroutines));setText('runtime-download',bytes(u.download_bytes));setText('runtime-errors',count((m.persistence_errors||0)+(u.account_persistence_errors||0)));
  setText('footer-workers',`任务 ${count(m.active_requests)} / ${count(m.worker_limit)}`);setText('footer-download',`下载 ${count(u.download_active)} / ${count(u.download_limit)}`);setText('footer-decode',`解码 ${count(u.validation_active)} / ${count(u.validation_limit)}`);
  const waits=[m.queued_requests,u.download_waiting,u.validation_waiting,u.verification_waiting,u.manual_verification_waiting,u.replenishment_waiting,u.hot_maintenance_waiting,u.cold_maintenance_waiting,m.response_waiting,u.pow_waiting,t.waiting,m.log_queue_waiting,d.waiting];
  const caps=[['任务执行',m.active_requests,m.worker_limit,'var(--coral)'],['图片下载',u.download_active,u.download_limit,'var(--purple)'],['图片解码',u.validation_active,u.validation_limit,'var(--mint)'],['前台校验',u.verification_active,u.verification_limit,'var(--amber)'],['手动校验',u.manual_verification_active,u.manual_verification_limit,'var(--mint)'],['热池补充',u.replenishment_active,u.replenishment_limit,'var(--coral)'],['热池维护',u.hot_maintenance_active,u.hot_maintenance_limit,'var(--amber)'],['冷池维护',u.cold_maintenance_active,u.cold_maintenance_limit,'var(--purple)'],['结果返回',m.response_active,m.response_limit,'var(--purple)'],['PoW 计算',u.pow_active,u.pow_limit,'var(--amber)'],['缩略图生成',t.active,t.limit,'var(--mint)'],['日志写入',m.log_active,m.log_writers,'var(--coral)'],['WebDAV 上传',d.active,d.limit,'var(--mint)']];
  $('#capacity-list').innerHTML=caps.map(([label,active,limit],i)=>`<div class="capacity-item"><div class="capacity-caption"><span>${label} <small>等待 ${count(waits[i])}</small></span><strong>${count(active)} <small>/ ${count(limit)}</small></strong></div><div class="capacity-track"><div class="capacity-fill" data-bar="${i}"></div></div></div>`).join('');
  caps.forEach(([,active,limit,color],i)=>{const bar=$(`[data-bar="${i}"]`);bar.style.width=`${Math.min(100,Math.max(0,100*(active||0)/(limit||1)))}%`;bar.style.background=color;});
  $('#account-summary').innerHTML=`<span class="summary-chip">账号总数 <strong>${count(p.total_accounts)}</strong></span><span class="summary-chip"><i class="status-dot"></i>已启用 <strong>${count(p.enabled_accounts)}</strong></span><span class="summary-chip">已停用 <strong>${count(p.disabled_accounts)}</strong></span><span class="summary-chip">热池 <strong>${count(p.hot_accounts)}</strong></span><span class="summary-chip">冷池 <strong>${count(p.cold_accounts)}</strong></span><span class="summary-chip">额度刷新 成功 / 失败 / 进行中 <strong>${count(u.account_info_refresh_succeeded??u.account_refresh_succeeded)} / ${count(u.account_info_refresh_failed??u.account_refresh_failed)} / ${count(u.account_info_refresh_active)}</strong></span><span class="summary-chip">AT 刷新 成功 / 失败 / 进行中 <strong>${count(u.access_token_refresh_succeeded)} / ${count(u.access_token_refresh_failed)} / ${count(u.access_token_refresh_active)}</strong></span><span class="summary-chip">空闲槽位 <strong>${count(p.available_slots)}</strong></span>`;
  drawChart();
  renderAccountRefreshRuns(m.account_refresh_runs||[]);
  $$("#account-summary .summary-chip").forEach((chip,index)=>{if(index===5||index===6)chip.remove();});
}
function renderAccountRefreshRuns(runs){
 const host=$("#account-refresh-runs");if(!host)return;
 const labels={hot_maintenance:"热池维护",cold_maintenance:"冷池维护",replenishment:"热池补充",manual_quota:"手动刷新额度",manual_at:"手动刷新 AT"};
 const status={running:"进行中",completed:"已完成",interrupted:"已中断",never:"尚无记录"};
 host.innerHTML=(runs||[]).map(run=>{
  const live=run.status==='running',hasRun=run.status!=='never';
  const when=hasRun?date(run.started_at)+(live?' · 已运行 '+duration(Date.now()-new Date(run.started_at).getTime()):' → '+date(run.finished_at)):'尚无刷新记录';
  const progress=run.total?Math.min(100,Math.round(100*run.processed/run.total)):0;
  const errors=(run.errors||[]).length?'<details class="refresh-errors"><summary>失败明细 '+count(run.failed)+'（最多展示 100 条）</summary>'+run.errors.map(item=>'<div class="job-error-item"><strong>'+escapeHTML(item.email||item.account_id||'账号')+'</strong><br>'+escapeHTML(item.message)+'</div>').join('')+'</details>':'';
  return '<div class="refresh-run '+(live?'is-running':'')+'"><div class="refresh-run-heading"><strong>'+escapeHTML(labels[run.source]||run.source_label||run.source)+'</strong><span class="badge '+(live?'success':run.status==='interrupted'?'failed':'neutral')+'">'+escapeHTML(status[run.status]||run.status)+'</span></div><div class="refresh-run-meta">'+escapeHTML(when)+' · '+escapeHTML(run.kind_label||'额度刷新')+'</div><div class="refresh-run-stats"><span>目标 <b>'+(hasRun?count(run.total):'—')+'</b></span><span>已处理 <b>'+(hasRun?count(run.processed):'—')+'</b></span><span>成功 <b>'+(hasRun?count(run.succeeded):'—')+'</b></span><span>失败 <b>'+(hasRun?count(run.failed):'—')+'</b></span><span>执行中 <b>'+(hasRun?count(run.active):'—')+'</b></span><span>热池账号 <b>'+(hasRun?count(run.hot_accounts):'—')+'</b></span><span>冷池账号 <b>'+(hasRun?count(run.cold_accounts):'—')+'</b></span></div>'+(live?'<progress max="100" value="'+progress+'" aria-label="刷新进度"></progress>':'')+'<div class="refresh-token-stats">RT 刷新：成功 '+(hasRun?count(run.token_refresh_succeeded):'—')+' · 失败 '+(hasRun?count(run.token_refresh_failed):'—')+'</div>'+errors+'</div>';
 }).join('')||'<div class="empty-cell">尚无账号刷新记录</div>';
}
function drawChart() {
  const samples=state.samples;
  const w=720,h=190,left=62,right=8,top=9,bottom=26,plotH=h-top-bottom,plotW=w-left-right;
  const metric=state.demo?'active_requests':$('#history-metric').value;
  const axis=value=>metric.includes('bytes')?bytes(value):metric==='system.cpu_percent'?value.toFixed(0)+'%':Math.round(value).toLocaleString('zh-CN');
  const max=Math.max(10,...samples.map(p=>Math.max(p.active,p.waiting)))*1.18;
  const first=samples[0]?.time||0,span=(samples.at(-1)?.time||0)-first;
  const x=i=>left+(span>0?(samples[i].time-first)/span:0)*plotW;
  const y=value=>top+plotH-value/max*plotH;
  const grid=Array.from({length:4},(_,i)=>{const value=max*(3-i)/3,yy=y(value);return `<line x1="${left}" y1="${yy}" x2="${w-right}" y2="${yy}" stroke="#eeeee7" stroke-dasharray="3 5"/><text x="0" y="${yy+3}">${axis(value)}</text>`;}).join('');
  const line=key=>samples.map((p,i)=>`${i?'L':'M'} ${x(i).toFixed(2)} ${y(p[key]).toFixed(2)}`).join(' ');
  const area=samples.length ? `${line('active')} L ${x(samples.length-1)} ${h-bottom} L ${left} ${h-bottom} Z` : '';
  const labels=samples.length ? [0,Math.floor((samples.length-1)/2),samples.length-1].map((i,j)=>`<text x="${x(i)}" y="${h-3}" text-anchor="${j===0?'start':j===2?'end':'middle'}">${new Date(samples[i].time).toLocaleTimeString('zh-CN',{timeZone:'Asia/Shanghai',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false})}</text>`).join('') : '';
  $('#concurrency-chart').innerHTML=`<svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="none" role="img" aria-label="监控历史趋势"><defs><linearGradient id="chart-fill" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#e96b56" stop-opacity=".13"/><stop offset="100%" stop-color="#e96b56" stop-opacity="0"/></linearGradient></defs>${grid}<path d="${area}" fill="url(#chart-fill)"/><path d="${line('active')}" fill="none" stroke="#e96b56" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" vector-effect="non-scaling-stroke"/><path d="${line('waiting')}" fill="none" stroke="#a28acf" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" vector-effect="non-scaling-stroke"/>${labels}</svg>${samples.length<2?'<div class="chart-empty">采样后在这里显示实时趋势</div>':''}`;
  if(samples.length) setText('last-sample',`最近采样 ${new Date(samples.at(-1).time).toLocaleTimeString('zh-CN',{timeZone:'Asia/Shanghai',hour12:false})}`);
}
async function refreshMetrics() {
  if(state.fetching||document.hidden||(!state.demo&&!state.connected))return;
  state.fetching=true;$('#refresh-button').classList.add('loading');
  try {
    const m=state.demo?metricSnapshot():await api('/admin/metrics');
    state.metrics=m;if(state.demo){state.samples.push({time:Date.now(),active:m.active_requests||0,waiting:m.upstream?.download_waiting||0});if(state.samples.length>60)state.samples.shift();}else{await refreshMonitorHistory();}
    renderMetrics(m);renderExtraMetrics(m);updateConnectionUI();refreshResults();
  } catch(error){updateConnectionUI(error.message);}finally{state.fetching=false;$('#refresh-button').classList.remove('loading');}
}
function resetTimer(){clearInterval(state.timer);const seconds=Number($('#refresh-interval').value);if(seconds)state.timer=setInterval(refreshMetrics,seconds*1000);}
const demoDefinitions = [
 ['CORE_POW_CONCURRENCY','PoW 计算并发','concurrency',0,'0 表示自动使用可用 CPU 数的一半（至少 1）；正数指定同时计算上限。与图片解码及缩略图共享 CPU，实际容量见运行概览。',['CORE_IMAGE_WORKERS','CORE_VALIDATION_CONCURRENCY','CORE_THUMBNAIL_CONCURRENCY','CORE_TOTAL_TIMEOUT']],
 ['CORE_THUMBNAIL_CONCURRENCY','缩略图生成并发','output',1,'首次读取未缓存图片时，同时生成缩略图的数量；已有缓存不占名额。提高会增加 CPU 与解码内存占用，独立于生图下载和解码槽位。',['CORE_VALIDATION_CONCURRENCY','CORE_POW_CONCURRENCY','CORE_MAX_IMAGE_BYTES']],
 ['CORE_LOG_WRITERS','日志写入线程','output',2,'后台批量写入调用日志的并行数。提高可减少日志积压，但会增加 PostgreSQL 写入竞争；不占图片执行槽位。',['CORE_LOG_QUEUE_SIZE','CORE_DB_CONNECTIONS']],
 ['CORE_LOG_QUEUE_SIZE','日志等待队列','output',2048,'图片请求完成后等待写入日志的主队列和溢出队列容量各为此值。主队列满时先进入溢出队列，只有两级队列都满才同步写入，减少日志落库对图片响应的阻塞；不会静默丢日志。',['CORE_LOG_WRITERS','CORE_DB_CONNECTIONS']],
 ['CORE_IMAGE_WORKERS','同时执行的图片任务','concurrency',1000,'最多同时处理的生图请求数。一个请求的多张图片在请求内依次生成。',['CORE_ACCOUNT_SLOTS','CORE_IMAGE_QUEUE_SIZE']],
 ['CORE_IMAGE_QUEUE_SIZE','图片任务等待队列','concurrency',1000,'执行名额占满后的等待容量；执行与排队名额都占满时返回 429。',['CORE_IMAGE_WORKERS','CORE_TOTAL_TIMEOUT']],
 ['CORE_ACCOUNT_SLOTS','每个账号的生成槽位','concurrency',1,'单个账号同时承接的生成数。可用账号数量乘以该值决定账号侧总槽位。',['CORE_IMAGE_WORKERS']],
 ['CORE_DOWNLOAD_CONCURRENCY','图片下载并发','concurrency',100,'同时执行的图片下载数。影响连接、带宽竞争和下载排队；与解码并发不相乘。',['CORE_IMAGE_WORKERS','CORE_VALIDATION_CONCURRENCY','CORE_DOWNLOAD_TIMEOUT']],
 ['CORE_VALIDATION_CONCURRENCY','图片解码并发','concurrency',10,'同时完整解码校验的图片数。影响 CPU 和内存；解码等待也消耗下载超时。',['CORE_DOWNLOAD_CONCURRENCY','CORE_MAX_IMAGE_BYTES','CORE_DOWNLOAD_TIMEOUT']],
 ['CORE_RESPONSE_CONCURRENCY','图片结果返回并发','concurrency',32,'限制结果读取与返回操作，尤其影响 Base64 响应的内存和带宽占用。',['CORE_RESPONSE_FORMAT','CORE_IMAGE_WORKERS']],
 ['CORE_VERIFY_CONCURRENCY','账号校验并发','accounts',50,'同时校验或续期的账号数量。同一账号的重复校验会合并等待。',['CORE_AVAILABILITY_TTL','CORE_METADATA_TIMEOUT']],
 ['CORE_HOT_POOL_SIZE','基础热池数量','accounts',500,'热池基础规模，使用冷池账号时自动扩张，不限制生成并发。',['CORE_HOT_IDLE']],
 ['CORE_HOT_IDLE','热池闲置退出时间','accounts',86400,'闲置超过该时间后缩回基础热池；不移除正在使用的账号。',['CORE_HOT_POOL_SIZE'],'秒'],
 ['CORE_HOT_MAINTENANCE_INTERVAL','热池维护间隔','accounts',1800,'按每个账号最近一次成功校验或生图活性判断。',['CORE_VERIFY_CONCURRENCY'],'秒'],
 ['CORE_COLD_MAINTENANCE_INTERVAL','冷池维护间隔','accounts',86400,'冷池低频保活，独立使用一组刷新名额。',['CORE_VERIFY_CONCURRENCY'],'秒'],
 ['CORE_AVAILABILITY_TTL','账号可用性有效期','accounts',900,'近期校验或生图成功任一时间在有效期内即可复用；AT 过期检查仍会执行。',['CORE_VERIFY_CONCURRENCY'],'秒'],
 ['CORE_TOTAL_TIMEOUT','图片请求总预算','timeouts',120,'普通请求执行和切号共用预算；生成流硬超时后的恢复豁免总预算，仍受阶段超时与切号次数限制。',['CORE_SSE_TIMEOUT','CORE_POLL_TIMEOUT','CORE_SWITCH_RETRIES'],'秒'],
 ['CORE_SSE_TIMEOUT','上游生成流硬超时','timeouts',80,'单次生成流的最长等待时间，到期进入结果恢复与补查流程。',['CORE_POLL_TIMEOUT','CORE_SWITCH_RETRIES'],'秒'],
 ['CORE_POLL_TIMEOUT','图片结果补查超时','timeouts',10,'生成流未取得完整图片标识时，限制补查等待。',['CORE_SSE_TIMEOUT','CORE_SWITCH_RETRIES'],'秒'],
 ['CORE_DOWNLOAD_TIMEOUT','单次图片下载超时','timeouts',15,'获得下载名额后开始计时，包含下载传输与解码等待；下载名额排队受外围预算控制。',['CORE_DOWNLOAD_CONCURRENCY','CORE_VALIDATION_CONCURRENCY','CORE_DOWNLOAD_RETRIES'],'秒'],
 ['CORE_METADATA_TIMEOUT','账号与元数据请求超时','timeouts',30,'限制账号信息与元数据子请求，一次完整校验还受外围预算控制。',['CORE_VERIFY_CONCURRENCY'],'秒'],
 ['CORE_SWITCH_RETRIES','最大切号重试次数','timeouts',2,'首个账号失败后的最大切换次数。2 表示最多尝试 3 个账号。',['CORE_TOTAL_TIMEOUT','CORE_DOWNLOAD_RETRIES'],'次'],
 ['CORE_DOWNLOAD_RETRIES','图片下载重试次数','timeouts',1,'同一张图片下载失败后的追加尝试次数；图片地址明确返回 File not found 时，也按此次数在原账号短重试。地址解析整体受元数据超时控制，重试耗尽再切号。',['CORE_DOWNLOAD_TIMEOUT','CORE_METADATA_TIMEOUT','CORE_SWITCH_RETRIES'],'次'],
 ['CORE_DB_CONNECTIONS','PostgreSQL 业务连接池','output',32,'业务读写连接数。另有 1 个实例租约连接，总连接数为该值加 1。',['CORE_IMAGE_WORKERS']],
 ['CORE_MAX_IMAGE_BYTES','单张图片大小上限','output',67108864,'拒绝超过上限的图片下载。默认 64 MiB，需结合解码并发评估内存。',['CORE_VALIDATION_CONCURRENCY'],'字节'],
 ['CORE_PUBLIC_URL','图片公开访问地址','output','','留空按当前请求的 IP、域名和端口生成图片 URL。填写域名默认 HTTPS；HTTPS 反代请配置完整公开地址。',['CORE_RESPONSE_FORMAT'],'','text'],
 ['CORE_RESPONSE_FORMAT','默认结果格式','output','url','URL 返回图片地址；Base64 将图片嵌入响应，会增加数据量与内存占用。',['CORE_ALLOW_USER_RESPONSE_FORMAT','CORE_RESPONSE_CONCURRENCY'],'','select'],
 ['CORE_ALLOW_USER_RESPONSE_FORMAT','允许调用方指定返回格式','output',true,'开启后接受调用方格式，并兼容 base64、b64_json 等别名。',['CORE_RESPONSE_FORMAT'],'','boolean']
];
function demoSettings(){return {settings:demoDefinitions.map(([key,label,group,value,description,related,unit,kind])=>({key,label,group,value,default:value,description,related,unit,kind:kind||'number',min:['CORE_POW_CONCURRENCY','CORE_IMAGE_QUEUE_SIZE','CORE_SWITCH_RETRIES','CORE_DOWNLOAD_RETRIES'].includes(key)?0:1})),limits:[{label:'单次请求图片数量',value:'1–4 张',description:'当前接口固定范围；一个请求内依次生成。'},{label:'请求体大小',value:'1 MiB',description:'当前 HTTP 接口固定上限。'}]};}
function installSettings(data) {
  state.settings=data.settings;state.limits=data.limits;state.revision=data.revision??0;
  state.draft=Object.fromEntries(state.settings.map(s=>[s.key,s.saved_value??s.value]));
  state.saved=JSON.stringify(state.draft);renderSettings();
}
function validSetting(setting,value){if(setting.kind==='number')return typeof value==='number'&&Number.isSafeInteger(value)&&value>=(setting.min??1);if(setting.kind==='boolean')return typeof value==='boolean';if(setting.kind==='text')return typeof value==='string';return value==='url'||value==='b64_json';}
function settingsValid(){for(const setting of state.settings){if(!validSetting(setting,state.draft[setting.key])){toast(`请检查「${setting.label}」的值`);navigate('settings');selectGroup(setting.group);$(`[data-setting="${setting.key}"]`)?.focus();return false;}}return true;}
function updateDraftStatus(message){const dirty=JSON.stringify(state.draft)!==state.saved;$('.settings-savebar').classList.toggle('dirty',dirty);setText('draft-state',message||(dirty?'有尚未保存的修改':state.demo?'演示设置未修改':'设置已与服务同步'));}
function selectGroup(group){if(!groups[group])return;state.group=group;renderSettings();}
function renderSettings(){
  const [title,description]=groups[state.group];setText('settings-group-title',title);setText('settings-group-description',description);
  $$('[data-group]').forEach(el=>el.classList.toggle('active',el.dataset.group===state.group));
  const access=state.group==='access',webdav=state.group==='webdav',proxy=state.group==='proxy',models=state.group==='models',custom=access||webdav||proxy||models;$('#models-panel').classList.toggle('hidden',!models);$('#proxy-panel').classList.toggle('hidden',!proxy);$('.settings-panel').classList.toggle('hidden',custom);$('.fixed-limits').classList.toggle('hidden',custom);$('.settings-savebar').classList.toggle('hidden',custom);$('#access-panel').classList.toggle('hidden',!access);$('#webdav-panel').classList.toggle('hidden',!webdav);$('#reset-settings').classList.toggle('hidden',custom);if(models){renderModels();return;}if(access){renderAccess();return;}if(webdav){renderWebDAV();return;}if(proxy){renderProxy();return;}
  if(!state.settings.length){$('#settings-fields').innerHTML='<div class="empty-cell">登录后查看配置。</div>';return;}
  const labels=Object.fromEntries(state.settings.map(s=>[s.key,s.label]));
  $('#settings-fields').innerHTML=state.settings.filter(s=>s.group===state.group).map(s=>{
    const value=state.draft[s.key];
    const control=s.kind==='boolean'?`<label class="toggle"><input type="checkbox" data-setting="${s.key}" aria-label="${escapeHTML(s.label)}" ${value?'checked':''}><span class="toggle-track"></span></label>`:s.kind==='select'?`<select data-setting="${s.key}" aria-label="${escapeHTML(s.label)}"><option value="url" ${value==='url'?'selected':''}>URL 地址</option><option value="b64_json" ${value==='b64_json'?'selected':''}>Base64</option></select>`:s.kind==='text'?`<input type="text" value="${escapeHTML(value)}" data-setting="${s.key}" aria-label="${escapeHTML(s.label)}" placeholder="留空自动识别访问地址" spellcheck="false">`:`<input type="number" min="${s.min??1}" step="1" value="${escapeHTML(value)}" data-setting="${s.key}" aria-label="${escapeHTML(s.label)}">${s.unit?`<span class="unit">${escapeHTML(s.unit)}</span>`:''}`;
    return `<div class="setting-row${s.kind==='text'?' setting-text-row':''}" id="row-${s.key}"><div><div class="setting-label">${escapeHTML(s.label)}<span class="default-note">默认 ${escapeHTML(s.kind==='text'&&s.default===''?'自动识别':s.default)}</span></div><p class="setting-description">${escapeHTML(s.description)}</p><div class="setting-key">${s.key}</div><div class="apply-note">当前生效：${escapeHTML(s.kind==='text'&&s.value===''?'自动识别':s.value)}${s.unit||''} · ${s.apply==='restart'?'重启后生效':'在线生效'}${s.pending?' · 有待生效更改':''}</div><div class="setting-related"><span>关联</span>${s.related.map(key=>`<button class="related-chip" data-related="${key}">${escapeHTML(labels[key]||key)}</button>`).join('')}</div></div><div class="setting-control">${control}</div></div>`;
  }).join('');
  $('#fixed-limits-content').innerHTML=state.limits.map(s=>`<div class="fixed-limit"><div><span>${escapeHTML(s.label)}</span><strong>${escapeHTML(s.value)}</strong></div><p>${escapeHTML(s.description)}</p></div>`).join('');
  updateDraftStatus();
}
function envText(){return ['# Image Core 配置导出','# 将这些项合并到现有 .env；保留原有数据库地址和密钥。','# 服务端保存的同名设置优先于环境变量。','',...state.settings.flatMap(s=>[`# ${s.label}：${s.description}`,`${s.key}=${state.draft[s.key]}${s.unit==='秒'?'s':''}`,''])].join('\n');}
function resetLists(){accountQuotaSummary.reset();resetAccountSelection();storageState.version++;storageState.busy=false;storageState.policies={};storageState.jobs={};imageState.version++;imageState.cursors=[''];imageState.page=0;imageState.next='';for(const kind of ['images','logs'])delete $('#'+kind+'-retention-form').dataset.dirty;for(const list of Object.values(state.lists)){list.cursors=[''];list.page=0;list.next='';list.items=[];list.total=null;list.version++;}}
function demoAccount(i){return {id:`acc_${String(i+1).padStart(5,'0')}`,email:`studio.${['willow','atlas','olive','amber','nova','luna','cedar','moss'][i%8]}${i+1}@example.com`,score:Math.max(25,100-(i*7)%76),enabled:i%9!==8,token_tail:['Hk9mQ2','8vR3nP','d6BxW1','4zL7aE'][i%4],has_refresh_token:i%4!==0,has_password:i%3!==0,has_totp:i%3===1,refresh_token_status:i%4===0?'missing':i%4===1?'valid':i%4===2?'unverified':'invalid',verified_at:new Date(Date.now()-(i+1)*76000).toISOString(),success_at:new Date(Date.now()-(i+1)*121000).toISOString()};}
function demoRequest(i){return {id:`task_${['a4f90c','b3e78d','c6a21f','d9b42e'][i%4]}${String(1042+i)}7b82`,created_at:new Date(Date.now()-(i+1)*117000).toISOString(),model:'gpt-image-2',is_async:i%3===1,response_format:i%5===3?'b64_json':'url',status:i%17===9?'failed':i%13===6?'safety_rejected':'succeeded',duration_ms:Math.round((25+17*Math.abs(Math.sin(i*1.9)))*1000),switch_count:i%7===4?1:0};}
function listParams(kind){return {search:$(`#${kind}-search`).value.trim(),status:$(`#${kind}-status`).value,...(kind==='accounts'?{group_id:accountGroupState.selected,route:$('#accounts-route').value,plan:$('#accounts-plan').value,credentials_complete:$('#accounts-credentials-complete').value,imported_from:$('#accounts-imported-from').value,imported_to:$('#accounts-imported-to').value,...(state.accountSort.field?{sort:state.accountSort.field,order:state.accountSort.order}:{})}:{}),...(kind==='logs'?{request_kind:$('#logs-kind').value,api_key_id:$('#logs-key').value,async:$('#logs-async').value,response_format:$('#logs-format').value,from:$('#logs-from').value,to:$('#logs-to').value}:{})};}
function demoList(kind){const l=state.lists[kind],{search,status,...filters}=listParams(kind);let all=Array.from({length:kind==='accounts'?48:65},(_,i)=>kind==='accounts'?demoAccount(i):demoRequest(i));all=all.filter(row=>(!search||(row.email||row.id).toLowerCase().includes(search.toLowerCase())||row.id.includes(search))&&(!status||(kind==='accounts'?(status==='enabled')===row.enabled:row.status===status)));if(kind==='logs')all=all.filter(row=>(!filters.async||String(row.is_async)===filters.async)&&(!filters.response_format||row.response_format===filters.response_format)&&(!filters.from||new Date(row.created_at)>=new Date(filters.from+'T00:00:00+08:00'))&&(!filters.to||new Date(row.created_at)<new Date(new Date(filters.to+'T00:00:00+08:00').getTime()+86400000)));if(kind==='accounts'&&filters.credentials_complete)all=all.filter(row=>String(Boolean(row.email?.trim()&&row.has_password&&row.has_totp))===filters.credentials_complete);if(kind==='accounts'&&filters.sort){const field=filters.sort,order=filters.order==='desc'?-1:1;all.sort((a,b)=>{const av=field==='score'?Number(a.score)||0:new Date(a[field]||0).getTime(),bv=field==='score'?Number(b.score)||0:new Date(b[field]||0).getTime();return (av-bv)*order||String(a.id).localeCompare(String(b.id))*order;});}return {items:all.slice(l.page*20,l.page*20+20),next_cursor:all.length>(l.page+1)*20?`demo-${l.page+1}`:'',total:all.length};}
async function loadList(kind,reset=false){
  const list=state.lists[kind];if(reset){list.cursors=[''];list.page=0;list.next='';list.total=null;}
  updatePagination(kind);
  const version=++list.version;
  if(!state.demo&&!state.connected){renderEmpty(kind,'登录后查看记录。');return;}
  $(`#${kind}-body`).innerHTML=`<tr><td colspan="${tableColspan(kind)}" class="empty-cell">正在读取…</td></tr>`;
  try {
    if(kind==='accounts')await loadAccountGroups();
    const activeFilters=listParams(kind),{search,...filters}=activeFilters,params=new URLSearchParams({limit:'20',q:search,...filters,cursor:list.cursors[list.page]||''});
    if(kind==='accounts')void accountQuotaSummary.load(activeFilters,{force:reset});
    const data=state.demo?demoList(kind):await api(`/admin/${kind==='accounts'?'accounts':'requests'}?${params}`);
    if(version!==list.version)return;list.items=data.items;list.next=data.next_cursor||'';if(kind==='logs'&&Number.isSafeInteger(data.total)&&data.total>=0)list.total=data.total;if(kind==='accounts')list.filters={...activeFilters};renderList(kind);
  } catch(error){if(version!==list.version)return;list.items=[];list.next='';list.total=null;renderEmpty(kind,error.message);}finally{if(version===list.version)updatePagination(kind);}
}
function tableColspan(kind){return kind==='accounts'?14:10;}
function accountCredentialBadge(present,label){
 if(typeof present!=='boolean')return '<span class="muted" title="服务未返回保存状态">未知</span>';
 return `<span class="badge ${present?'success':'neutral'}" title="${escapeHTML(label)}${present?'已保存；不代表有效或可解密':'未保存'}">${present?'已保存':'未保存'}</span>`;
}
function renderEmpty(kind,message){$(`#${kind}-body`).innerHTML=`<tr><td colspan="${tableColspan(kind)}" class="empty-cell">${icon(kind==='accounts'?'users':'log')}${escapeHTML(message)}</td></tr>`;if(kind==='accounts')updateAccountSelectionUI();updatePagination(kind);}
function requestKindBadge(kind){const label={image:'图片',file:'文件',text:'对话',search:'对话',audio:'语音'}[kind]||'未记录';return `<span class="badge neutral">${label}</span>`;}
function statusBadge(status){const cls=status==='succeeded'?'success':status==='safety_rejected'?'safety':'failed';const label=status==='succeeded'?'生成成功':status==='safety_rejected'?'安全审核拒绝':'生成失败';return `<span class="badge ${cls}">${status==='succeeded'?icon('check'):''}${label}</span>`;}
function refreshTokenBadge(status){const states={valid:['success','RT 可用'],invalid:['failed','RT 失效'],pending:['safety','待确认'],unverified:['neutral','未验证'],missing:['neutral','未配置']};const [kind,label]=states[status]||states.unverified;return `<span class="badge ${kind}">${label}</span>`;}
function accountRecoveryText(row){if(!row.recovery_at)return "未提供恢复时间";if(row.recovery_precision==="date"){const d=new Date(row.recovery_at);return `上游提示 ${d.toLocaleDateString("zh-CN",{timeZone:"Asia/Shanghai"})}，具体时刻未知`;}return date(row.recovery_at);}
function accountAvailabilityBadge(row){const states={available:['success','可用'],disabled:['neutral','已停用'],cooling:['safety','冷却中'],rate_limited:['failed','限流中']};const [kind,label]=states[row.availability_status]||states.available;const recovery=row.recovery_at?`<span class="table-subtitle">预计恢复 ${escapeHTML(accountRecoveryText(row))}</span>`:'';return `<span class="badge ${kind}" title="${escapeHTML(row.availability_reason||label)}">${label}</span>${recovery}`;}
function imageResizeBadge(row){
 if(row.request_kind&&row.request_kind!=='image')return '<span class="muted">—</span>';
 if(row.image_resized===true)return '<span class="badge coral-badge" title="至少一张图片经过本地尺寸缩放，详情可查看每张图片的尺寸">已缩放</span>';
 if(row.image_resized===false)return '<span class="badge neutral" title="已记录的图片未进行本地尺寸缩放">未缩放</span>';
 return '<span class="muted" title="旧日志或未得到图片时没有处理记录">未记录</span>';
}
function imageProcessingDetails(attempt){
 const images=attempt.image_processing||[];
 if(!images.length)return '';
 const reasons={not_requested:'未指定本地缩放目标（缩放关闭或尺寸为 auto）',already_matches:'上游尺寸与请求一致',gif_passthrough:'GIF 保留原图与动画',resized:'已按请求边界等比例缩放',reencoded:'经过本地重编码，未改变尺寸'};
 return '<div class="image-processing-details">'+images.map((p,i)=>'<div class="image-processing-heading"><strong>图片 '+(i+1)+'</strong> '+imageResizeBadge({image_resized:p.resized})+'</div><p class="small muted">'+escapeHTML(reasons[p.reason]||p.reason||'')+'</p><div class="stages-grid"><div><span>上游原始尺寸</span><span>'+escapeHTML(p.original_width+' × '+p.original_height)+'</span></div><div><span>请求缩放边界</span><span>'+escapeHTML(p.target_width?p.target_width+' × '+p.target_height:'未设置')+'</span></div><div><span>最终输出尺寸</span><span>'+escapeHTML(p.output_width+' × '+p.output_height)+'</span></div></div>').join('')+'</div>';
}
function renderList(kind){
  const list=state.lists[kind];if(!list.items.length){renderEmpty(kind,'没有符合筛选条件的记录。');return;}
  const colors=['mint','purple','amber','coral'];
  $(`#${kind}-body`).innerHTML=list.items.map((row,i)=>kind==='accounts'?`<tr><td><div class="account-cell"><input class="account-row-check" type="checkbox" data-account-select="${escapeHTML(row.id)}" aria-label="选择 ${escapeHTML(row.email||row.id)}" ${(accountSelection.allMatching||accountSelection.ids.has(row.id))?'checked':''}><span class="account-avatar ${colors[i%4]}">${escapeHTML((row.email||row.id).slice(0,2).toUpperCase())}</span><span><span class="table-primary">${escapeHTML(row.email||'未填写邮箱')}</span><span class="table-subtitle mono">${escapeHTML(row.id)}</span></span></div></td><td><span class="badge ${row.enabled?'success':'neutral'}">${row.enabled?'已启用':'已停用'}</span><span class="table-subtitle">${row.hot?'热池':'冷池'} · 额度 ${row.quota==null?'未知':count(row.quota)}</span></td><td><span class="score-cell"><strong>${count(row.score)}</strong><span class="capacity-track"><span class="capacity-fill mint-score" data-score="${i}"></span></span></span></td><td class="mono" aria-label="调用成功 ${count(row.call_success_count)} 次，失败 ${count(row.call_failure_count)} 次，不含安全审核拒绝"><span class="badge success" title="调用成功次数">${count(row.call_success_count)}</span><span class="muted"> / </span><span class="badge failed" title="调用失败次数">${count(row.call_failure_count)}</span></td><td class="mono">··· ${escapeHTML(row.token_tail)}</td><td>${refreshTokenBadge(row.refresh_token_status)}</td><td>${accountCredentialBadge(row.has_password,'密码')}</td><td>${accountCredentialBadge(row.has_totp,'2FA 密钥')}</td><td><span class="badge neutral">${escapeHTML(row.route==='codex'?'Codex':row.route==='web'?'Web':'未知')}</span></td><td><span class="badge neutral">${escapeHTML(row.plan||'未知')}</span></td><td>${escapeHTML(date(row.verified_at))}</td><td class="time-cell">${escapeHTML(row.imported_at?importDate(row.imported_at):'未记录')}</td><td><span class="table-primary">${escapeHTML(row.group_name||'未分组')}</span><button class="text-button" data-group-account="${escapeHTML(row.id)}">调整分组</button></td><td><button class="text-button" data-account="${i}">详情 ${icon('chevron')}</button></td></tr>`:`<tr><td><span class="table-primary">${escapeHTML(row.model)}</span>${row.upstream_model&&row.upstream_model!==row.model?`<span class="table-subtitle">上游 ${escapeHTML(row.upstream_model)}</span>`:''}<span class="table-subtitle mono">${escapeHTML(row.id)}</span></td><td>${requestKindBadge(row.request_kind)}</td><td class="time-cell"><span>${escapeHTML(date(row.started_at))}</span><br><span class="muted">${escapeHTML(date(row.finished_at||row.created_at))}</span></td><td><span class="table-primary">${escapeHTML(row.api_key_name||'历史未记录')}</span><span class="badge ${row.is_async?'coral-badge':'neutral'}">${row.is_async?'异步':'同步'}</span></td><td class="mono">${escapeHTML(row.response_format==='b64_json'?'Base64':(row.response_format||'—').toUpperCase())}</td><td>${statusBadge(row.status)}</td><td>${imageResizeBadge(row)}</td><td class="mono">${duration(row.duration_ms)}<span class="table-subtitle">排队 ${duration(row.queue_ms)}</span></td><td>${count(row.switch_count)} 次</td><td><button class="text-button" data-request="${escapeHTML(row.id)}">详情 ${icon('chevron')}</button></td></tr>`).join('');
  if(kind==='accounts') list.items.forEach((row,i)=>{const cell=$(`#accounts-body tr:nth-child(${i+1}) td:nth-child(2)`);if(cell)cell.innerHTML=accountAvailabilityBadge(row)+`<span class="table-subtitle">${row.hot?'热池':'冷池'} · 额度 ${row.quota==null?'未知':count(row.quota)}</span>`;});
  if(kind==='accounts') $$('[data-score]').forEach(el=>{el.style.width=`${Math.min(100,Math.max(0,list.items[Number(el.dataset.score)].score))}%`;el.style.background='var(--mint)';el.style.display='block';});
  if(kind==='accounts')updateAccountSelectionUI();
  updatePagination(kind);
}
function updatePagination(kind){
  const list=state.lists[kind];$(`#${kind}-prev`).disabled=list.page===0;$(`#${kind}-next`).disabled=!list.next;
  const hasTotal=kind==='logs'&&Number.isSafeInteger(list.total)&&list.total>=0;
  setText(`${kind}-page`,hasTotal?`第 ${list.page+1} / ${Math.max(1,Math.ceil(list.total/20))} 页`:`第 ${list.page+1} 页`);
  if(kind==='logs')setText('logs-summary',`${hasTotal?'当前筛选共 '+count(list.total)+' 条':'当前筛选总数 —'} · 每页 20 条 · 最新记录优先`);
  if(kind==='accounts'){const names={score:'评分',verified_at:'最近校验成功',imported_at:'导入时间'};const field=state.accountSort.field;setText('accounts-count',`每页 20 条 · 按${field?names[field]:'账号 ID'}${field?(state.accountSort.order==='asc'?'正序':'倒序'):'正序'}`);}
}
function resetAccountSelection(){accountSelection.version++;accountSelection.ids.clear();accountSelection.allMatching=false;accountSelection.query=null;accountSelection.total=0;updateAccountSelectionUI();}
function updateAccountSelectionUI(){
 const bar=$('#account-selection-bar');if(!bar)return;
 const selected=accountSelection.allMatching?`已选择筛选结果的全部 ${count(accountSelection.total)} 个账号`:`已选择 ${count(accountSelection.ids.size)} 个账号`;
 setText('account-selection-count',selected);
 $('#accounts-select-matching').classList.toggle('hidden',accountSelection.allMatching||!state.lists.accounts.items.length);
 $('#accounts-select-page').checked=accountSelection.allMatching||Boolean(state.lists.accounts.items.length)&&state.lists.accounts.items.every(row=>accountSelection.ids.has(row.id));
 $('#accounts-select-page-head').checked=$('#accounts-select-page').checked;
 $('#accounts-select-page').disabled=accountSelection.allMatching||!state.lists.accounts.items.length;
 $('#account-selection-verify').disabled=(!accountSelection.allMatching&&!accountSelection.ids.size)||state.demo||!state.connected;
 $('#account-selection-refresh-at').disabled=(!accountSelection.allMatching&&!accountSelection.ids.size)||state.demo||!state.connected;
 $('#account-selection-delete').disabled=(!accountSelection.allMatching&&!accountSelection.ids.size)||state.demo||!state.connected;
 $('#account-selection-routing').disabled=(!accountSelection.allMatching&&!accountSelection.ids.size)||state.demo||!state.connected;
 for(const id of ['account-selection-enable','account-selection-disable'])$('#'+id).disabled=(!accountSelection.allMatching&&!accountSelection.ids.size)||state.demo||!state.connected;
 if($('#account-selection-move'))$('#account-selection-move').disabled=(!accountSelection.allMatching&&!accountSelection.ids.size)||!state.connected;
 $('#account-selection-clear').disabled=!accountSelection.allMatching&&!accountSelection.ids.size;
 for(const checkbox of $$('[data-account-select]'))checkbox.disabled=accountSelection.allMatching;
}
for(const id of ['accounts-imported-from','accounts-imported-to'])$('#'+id).addEventListener('change',()=>{resetAccountSelection();loadList('accounts',true);});
$('#accounts-imported-clear').addEventListener('click',()=>{$('#accounts-imported-from').value='';$('#accounts-imported-to').value='';resetAccountSelection();loadList('accounts',true);});
function accountSelectionPayload(){return accountSelection.allMatching?{all_matching:true,...accountSelection.query}:{ids:[...accountSelection.ids]};}
function initAccountSelectionUI(){
 const status=$('#accounts-status');if(status)status.innerHTML='<option value="">全部状态</option><option value="enabled">已启用</option><option value="available">可用</option><option value="rate_limited">限流中</option><option value="cooling">冷却中</option><option value="disabled">已停用</option>';
 const toolbar=$('#accounts-import')?.parentElement;
 if(!toolbar||$('#account-selection-bar'))return;
 toolbar.insertAdjacentHTML('afterend','<div class="account-selection-bar" id="account-selection-bar"><label class="account-select-page"><input type="checkbox" id="accounts-select-page">选择本页</label><span id="account-selection-count">未选择账号</span><button class="text-button" id="accounts-select-matching">选择全部筛选结果</button><div class="account-selection-actions"><button class="button small-button" id="account-selection-verify" disabled>刷新所选额度</button><button class="button small-button" id="account-selection-refresh-at" disabled>刷新所选 AT</button><button class="button small-button" id="account-selection-routing" disabled>修改线路/套餐</button><button class="button small-button" id="account-selection-enable" disabled>启用所选</button><button class="button small-button danger-button" id="account-selection-disable" disabled>停用所选</button><button class="button small-button danger-button" id="account-selection-delete" disabled>删除所选</button><button class="text-button" id="account-selection-clear" disabled>清除选择</button></div></div>');
 const first=$('#page-accounts thead th');
 if(first)first.insertAdjacentHTML('afterbegin','<label class="account-head-check"><input type="checkbox" id="accounts-select-page-head" aria-label="选择本页账号"></label>');
 $('#accounts-select-page-head').addEventListener('change',event=>{$('#accounts-select-page').checked=event.target.checked;$('#accounts-select-page').dispatchEvent(new Event('change'));});
 $('#accounts-select-page').addEventListener('change',event=>{
  if(accountSelection.allMatching)return;
  const missing=state.lists.accounts.items.filter(row=>!accountSelection.ids.has(row.id)).length;
  if(event.target.checked&&accountSelection.ids.size+missing>10000){event.target.checked=false;$('#accounts-select-page-head').checked=false;toast('跨页最多显式选择 10000 个账号；更大范围请使用“选择全部筛选结果”。');return;}
  for(const row of state.lists.accounts.items){if(event.target.checked)accountSelection.ids.add(row.id);else accountSelection.ids.delete(row.id);}
  renderList('accounts');
 });
 $('#accounts-body').addEventListener('change',event=>{
  const checkbox=event.target.closest('[data-account-select]');if(!checkbox||accountSelection.allMatching)return;
  if(checkbox.checked&&accountSelection.ids.size>=10000){checkbox.checked=false;toast('跨页最多显式选择 10000 个账号；更大范围请使用“选择全部筛选结果”。');return;}
  if(checkbox.checked)accountSelection.ids.add(checkbox.dataset.accountSelect);else accountSelection.ids.delete(checkbox.dataset.accountSelect);
  updateAccountSelectionUI();$('#accounts-select-page-head').checked=$('#accounts-select-page').checked;
 });
 $('#accounts-select-matching').addEventListener('click',async event=>{
  if(!state.lists.accounts.items.length)return;
  const current=listParams('accounts'),loaded=state.lists.accounts.filters;
  if(!loaded||current.search!==loaded.search||current.status!==loaded.status||current.group_id!==loaded.group_id||current.route!==loaded.route||current.plan!==loaded.plan||current.credentials_complete!==loaded.credentials_complete||current.imported_from!==loaded.imported_from||current.imported_to!==loaded.imported_to){loadList('accounts',true);toast('筛选条件已变化，列表刷新后再选择全部结果。');return;}
  const version=state.lists.accounts.version,selectionVersion=accountSelection.version;event.target.disabled=true;
  try{
   const data=await api('/admin/accounts/count?'+new URLSearchParams({q:current.search,status:current.status,group_id:current.group_id,route:current.route,plan:current.plan,credentials_complete:current.credentials_complete,imported_from:current.imported_from,imported_to:current.imported_to}));
   if(selectionVersion!==accountSelection.version||version!==state.lists.accounts.version||JSON.stringify(current)!==JSON.stringify(listParams('accounts')))return;
   accountSelection.ids.clear();accountSelection.allMatching=true;accountSelection.total=data.total;
   accountSelection.query={q:current.search,status:current.status,group_id:current.group_id,route:current.route,plan:current.plan,credentials_complete:current.credentials_complete,imported_from:current.imported_from,imported_to:current.imported_to};
   updateAccountSelectionUI();renderList('accounts');
  }catch(error){toast(error.message);}finally{event.target.disabled=false;}
 });
 $('#account-selection-clear').addEventListener('click',resetAccountSelection);
 $('#account-selection-verify').addEventListener('click',()=>confirmAccountSelection('verify'));
 $('#account-selection-refresh-at').addEventListener('click',()=>confirmAccountSelection('refresh_at'));
 $('#account-selection-delete').addEventListener('click',()=>confirmAccountSelection('delete'));
 $('#account-selection-routing').addEventListener('click',showBulkAccountRouting);
 $('#account-selection-enable').addEventListener('click',()=>showBulkAccountEnabled(true));
 $('#account-selection-disable').addEventListener('click',()=>showBulkAccountEnabled(false));
 updateAccountSelectionUI();
}
function confirmAccountSelection(action){
 if(state.demo||!state.connected){toast('请先连接真实服务。');return;}
 const total=accountSelection.allMatching?`当前筛选结果中的全部 ${count(accountSelection.total)} 个账号`:`${count(accountSelection.ids.size)} 个已选账号`;
 if(action==='verify'){
  const payload=accountSelectionPayload();
  showDetail(`<h2>刷新额度：${escapeHTML(total)}</h2><p>使用当前 AT 查询上游账号信息并更新额度。若 AT 已过期或被上游拒绝，系统可能自动用 RT 刷新 AT 后重试；这一步不等同于主动刷新 AT。</p><p>任务在后台运行，使用账号校验并发。</p><button class="button primary" id="confirm-selected-verify">开始刷新额度</button>`,'REFRESH ACCOUNT INFO');
  $('#confirm-selected-verify').onclick=async event=>{event.target.disabled=true;try{await startVerification(payload);resetAccountSelection();}catch(error){toast(error.message);if(event.target.isConnected)event.target.disabled=false;}};
  return;
 }
 if(action==='refresh_at'){
  const payload=accountSelectionPayload();
  showDetail(`<h2>刷新 AT：${escapeHTML(total)}</h2><p>使用每个账号的 RT 向上游换取新的 AT；如果上游轮换返回 RT，也会一起保存。没有 RT 或 RT 已失效的账号会记录为失败。</p><p>任务在后台运行，并受账号校验并发限制。</p><button class="button primary" id="confirm-selected-refresh-at">开始刷新 AT</button>`,'REFRESH ACCESS TOKEN');
  $('#confirm-selected-refresh-at').onclick=async event=>{event.target.disabled=true;try{await startTokenRefresh(payload);resetAccountSelection();}catch(error){toast(error.message);if(event.target.isConnected)event.target.disabled=false;}};
  return;
 }
 const payload=accountSelectionPayload();
 showDetail(`<h2>批量删除账号</h2><p>将从数据库及选号池中删除${escapeHTML(total)}。已接纳的请求可以继续退场，新请求不会再选中这些账号。此操作无法撤销。</p><p>如选择了全部筛选结果，任务会按当前搜索词、状态、分组及导入日期筛选逐批执行，不会包含筛选范围外的账号。</p><button class="button danger-button" id="confirm-selected-delete">确认批量删除</button>`,'DELETE ACCOUNTS');
 $('#confirm-selected-delete').onclick=async event=>{event.target.disabled=true;try{const job=await api('/admin/accounts/delete',{method:'POST',body:JSON.stringify(payload)});showJob(job);resetAccountSelection();refreshJobs();}catch(error){toast(error.message);if(event.target.isConnected)event.target.disabled=false;}};
}
function showBulkAccountEnabled(enabled){
 if(state.demo||!state.connected)return;
 const selection=accountSelectionPayload();
 if(!selection.all_matching&&!selection.ids.length)return;
 const sessionVersion=state.sessionVersion,action=enabled?'启用':'停用';
 const scope=selection.all_matching?`全部筛选结果中的 ${count(accountSelection.total)} 个账号`:`已选中的 ${count(selection.ids.length)} 个账号`;
 const note=enabled?'启用后仍按实际额度、冷却时间和允许线路进行调度，不会清除限流或强制恢复额度。':'停用后不再分配新的请求，已在执行的请求不会被强制中断。后台刷新不会自动重新启用这些账号。';
 showDetail(`<h2>批量${action}账号</h2><p>即将${action}${scope}。</p><p>${note}</p><p class="small muted">任务先固定筛选范围，再分批处理；保留账号凭据、线路、套餐、分组和调用记录。</p><div id="bulk-enabled-error" class="form-error" role="alert"></div><button class="button ${enabled?'primary':'danger-button'}" id="bulk-enabled-submit">确认${action}</button>`,'BULK ACCOUNT STATUS');
 const button=$('#bulk-enabled-submit'),error=$('#bulk-enabled-error');
 let submitting=false;
 button.onclick=async()=>{
  if(submitting||state.demo||!state.connected||state.sessionVersion!==sessionVersion)return;
  submitting=true;button.disabled=true;error.textContent='';
  try{
   const job=await api('/admin/accounts/enabled',{method:'POST',body:JSON.stringify({...selection,enabled})});
   if(state.demo||!state.connected||state.sessionVersion!==sessionVersion)return;
   resetAccountSelection();showJob(job);await refreshJobs();
  }catch(err){if(error.isConnected)error.textContent=err.message;}
  finally{submitting=false;if(button.isConnected)button.disabled=false;}
 };
}
function showBulkAccountRouting(){
 if(state.demo||!state.connected){toast('请先连接真实服务。');return;}
 const selection=accountSelectionPayload(),total=selection.all_matching?accountSelection.total:selection.ids.length;
 if(!total){toast('请先选择账号。');return;}
 const sessionVersion=state.sessionVersion;
 showDetail(`<h2>批量修改线路 / 套餐</h2><p>将修改${selection.all_matching?'当前全部筛选结果中的':'选中的'} <strong>${count(total)}</strong> 个账号。未选择修改的字段保持不变。</p><div class="oauth-fields"><div><label class="form-label" for="bulk-account-route">账号线路</label><select class="group-input" id="bulk-account-route"><option value="">保持不变</option><option value="web">Web</option><option value="codex">Codex</option></select></div><div><label class="form-label" for="bulk-account-plan">账号套餐</label><select class="group-input" id="bulk-account-plan"><option value="">保持不变</option><option value="free">Free</option><option value="plus">Plus</option><option value="pro">Pro</option><option value="team">Team</option><option value="enterprise">Enterprise</option></select></div></div><p class="small muted">线路修改只改变后续账号调度，不转换 AT/RT；套餐修改只改变本地标签，不会提升上游订阅或额度。账号凭据、分组、启停状态和调用统计保持不变。已开始的请求可能继续使用原线路。</p><p class="small muted">任务会先固定筛选结果中的账号范围，再每批 200 个处理；修改线路/套餐不会导致漏选或反复处理。</p><div id="bulk-routing-error" class="form-error" role="alert"></div><button class="button primary" id="bulk-routing-submit" disabled>确认批量修改</button>`,'BULK ACCOUNT ROUTING');
 const route=$('#bulk-account-route'),plan=$('#bulk-account-plan'),button=$('#bulk-routing-submit'),error=$('#bulk-routing-error');
 let submitting=false;
 const sync=()=>{button.disabled=submitting||(!route.value&&!plan.value);};
 const changed=()=>{error.textContent='';sync();};
 route.onchange=changed;plan.onchange=changed;
 button.onclick=async()=>{
  const payload={...selection};
  if(route.value)payload.target_route=route.value;
  if(plan.value)payload.target_plan=plan.value;
  if(!payload.target_route&&!payload.target_plan)return;
  if(submitting)return;submitting=true;sync();error.textContent='';
  try{
   const job=await api('/admin/accounts/routing',{method:'POST',body:JSON.stringify(payload)});
   if(state.sessionVersion!==sessionVersion)return;
   resetAccountSelection();showJob(job);await refreshJobs();
  }catch(e){if(error.isConnected)error.textContent=e.message;else toast(e.message);}finally{submitting=false;if(button.isConnected)sync();}
 };
}

function showDetail(html,eyebrow){delete $('#detail-content').dataset.jobId;setText('detail-eyebrow',eyebrow);$('#detail-content').innerHTML=html;if(!$('#detail-dialog').open)$('#detail-dialog').showModal();}
function editAccountRouting(a){
 if(!a)return;
 showDetail(`<h2>修改账号线路与套餐</h2><p class="mono">${escapeHTML(a.email||a.id)}</p><label class="form-label" for="account-route-edit">线路</label><select class="group-input" id="account-route-edit"><option value="web" ${a.route==='web'?'selected':''}>Web</option><option value="codex" ${a.route==='codex'?'selected':''}>Codex</option></select><label class="form-label" for="account-plan-edit">套餐</label><select class="group-input" id="account-plan-edit">${['free','plus','pro','team','enterprise'].map(v=>`<option value="${v}" ${a.plan===v?'selected':''}>${v}</option>`).join('')}</select><p class="small muted">这里只修改调度标签，不会改变账号真实权限、Token 签发来源或上游订阅。</p><div class="form-error" id="account-routing-error"></div><button class="button primary" id="account-routing-save">保存</button>`,'ACCOUNT ROUTING');
 $('#account-routing-save').onclick=async event=>{event.target.disabled=true;try{await api('/admin/accounts/'+encodeURIComponent(a.id),{method:'PATCH',body:JSON.stringify({route:$('#account-route-edit').value,plan:$('#account-plan-edit').value})});$('#detail-dialog').close();await loadList('accounts',true);toast('账号线路与套餐已更新。');}catch(error){setText('account-routing-error',error.message);event.target.disabled=false;}};
}
function accountDetail(i){const a=state.lists.accounts.items[i];if(!a)return;showDetail(`<h2>账号详情</h2><div class="account-detail-heading"><p>${escapeHTML(a.email||a.id)}</p><button class="button primary" data-account-test="${escapeHTML(a.id)}">能力测试</button></div><div class="detail-grid">${[['状态',a.availability_status==='rate_limited'?'限流中':a.availability_status==='cooling'?'冷却中':a.enabled?'可用':'已停用'],['状态原因',a.availability_reason||'无'],['预计恢复',accountRecoveryText(a)],['热池状态',a.hot?'热池':'冷池'],['图片额度',a.quota==null?'未知':count(a.quota)],['额度恢复时间',date(a.quota_reset_at)],['账号评分',a.score],['账号线路',a.route==='codex'?'Codex':a.route==='web'?'Web':'未知'],['账号套餐',a.plan||'未知'],['Token 尾号',`··· ${a.token_tail}`],['Refresh Token 状态',({'valid':'RT 可用','invalid':'RT 失效','pending':'待确认','unverified':'未验证','missing':'未配置'}[a.refresh_token_status]||'未验证')],['最近 RT 续期成功',date(a.last_token_refresh_at)],['最近 RT 续期错误',a.last_token_refresh_error||'无'],['导入时间',a.imported_at?importDate(a.imported_at):'未记录'],['最近校验成功',date(a.verified_at)],['最近账号信息刷新',date(a.last_refresh_at)],['最近刷新错误',a.last_refresh_error||'无'],['刷新退避至',date(a.next_refresh_at)],['最近生图成功',date(a.success_at)],['冷却至',date(a.available_at)],['限流至',a.recovery_precision==='date'?accountRecoveryText(a):date(a.rate_limited_until)],['限流来源',a.rate_limit_source||'无'],['限流原因',a.rate_limit_reason||'无'],['账号 ID',a.id]].map(([label,value])=>`<div class="detail-item"><span>${label}</span><strong>${escapeHTML(value)}</strong></div>`).join('')}</div><p>使用「完整导出」下载全部凭据、扩展元数据和归并记录。</p><div class="account-actions"><button class="button" data-manage="edit-routing" data-id="${escapeHTML(a.id)}">修改线路/套餐</button><button class="button" data-manage="verify" data-id="${escapeHTML(a.id)}">刷新额度</button><button class="button" data-manage="refresh_at" data-id="${escapeHTML(a.id)}">刷新 AT</button><button class="button" data-manage="toggle" data-id="${escapeHTML(a.id)}" data-enabled="${a.enabled?'false':'true'}">${a.enabled?'停用账号':'启用账号'}</button><button class="button danger-button" data-manage="delete" data-id="${escapeHTML(a.id)}">删除账号</button></div>`,'ACCOUNT DETAILS');}
async function requestDetail(id){
  showDetail('<h2>日志详情</h2><p>正在读取切号过程…</p>','REQUEST DETAILS');
  try {
    let row;
    if(state.demo){row=state.lists.logs.items.find(r=>r.id===id);row={...row,attempts:Array.from({length:1+row.switch_count},(_,i)=>({email:`studio.${i?'olive':'willow'}@example.com`,duration_ms:row.duration_ms/(1+row.switch_count),started_at:row.created_at,code:i<row.switch_count?'upstream_timeout':row.status==='failed'?'image_result_uncertain':row.status==='safety_rejected'?'content_policy_violation':'',stages_ms:{'账号校验':124,'上游生成流':28300,'图片下载':1238,'图片校验排队':34,'图片完整解码':279}})),error:row.status==='failed'?{code:'image_result_uncertain',message:'上游生成流超时，补查仍未取得完整图片。'}:null};}
    else row=await api(`/admin/requests/${encodeURIComponent(id)}`);
    if(!$('#detail-dialog').open)return;
    const knownStages={pow_solve:'PoW 计算',sse:'上游生成流',download:'图片下载',account_verify:'账号校验',download_wait:'下载排队',validation_wait:'解码排队'};
    activeRequestDetail=row;
    showDetail(`<h2>日志详情</h2><p class="mono">${escapeHTML(row.id)}</p><p class="small muted">调用 Key：${escapeHTML(row.api_key_name||'历史未记录')} <span class="mono">${escapeHTML(row.api_key_id||'')}</span></p><div class="detail-meta">${requestKindBadge(row.request_kind)}${statusBadge(row.status)}${imageResizeBadge(row)}<span class="badge neutral">${row.is_async?'异步':'同步'}</span><span class="badge neutral">${escapeHTML(row.response_format)}</span><span class="badge neutral">${duration(row.duration_ms)}</span></div><p class="small muted">开始 ${escapeHTML(date(row.started_at))} · 生成完成 ${escapeHTML(date(row.finished_at||row.created_at))} · 排队 ${duration(row.queue_ms)}</p>${row.error?`<div class="detail-error">${escapeHTML(row.error.message)}<div class="mono">${escapeHTML(row.error.code)}</div></div>`:''}<h3>账号尝试过程</h3><p class="small muted">${(row.attempts||[]).length} 次尝试 · 切号 ${(row.attempts||[]).filter((a,i,all)=>a.code&&i<all.length-1).length} 次</p><div class="attempt-timeline">${(row.attempts||[]).map((a,i)=>`<article class="attempt"><h3>${i+1}. ${escapeHTML(a.email||a.account_id)}</h3><p class="small muted">调用时分组：${escapeHTML(attemptGroupLabel(a))}</p><p>${escapeHTML(date(a.started_at))} · 使用 ${duration(a.duration_ms)}</p>${a.warning?`<div class="detail-error">${escapeHTML(a.warning.message)}<div class="mono">${escapeHTML(a.warning.code)}</div></div>`:''}${a.code?`<button type="button" class="badge ${a.code==='content_policy_violation'?'safety':'failed'} raw-response-trigger" data-attempt-response="${i}" title="查看上游原始响应">${escapeHTML(a.code)}</button>`:((a.diagnostics||a.file_diagnostics)?`<button type="button" class="badge success raw-response-trigger" data-attempt-response="${i}" title="查看链路诊断">生成成功</button>`:'<span class="badge success">生成成功</span>')}${imageProcessingDetails(a)}<div class="stages-grid">${Object.entries(a.stages_ms||{}).map(([key,value])=>`<div><span>${escapeHTML(knownStages[key]||key)}</span><span>${duration(value)}</span></div>`).join('')}</div></article>`).join('')||'<p>当前日志未记录账号尝试。</p>'}</div>${inputDownloadDetails(row)}${bodySections(row)}`,'REQUEST DETAILS');
    installBodySections(id);
  }catch(error){if($('#detail-dialog').open)showDetail(`<h2>读取失败</h2><p>${escapeHTML(error.message)}</p>`,'REQUEST DETAILS');}
}

$$('.nav-item').forEach(button=>button.addEventListener('click',()=>navigate(button.dataset.page)));
window.addEventListener('hashchange',()=>navigate(location.hash.slice(1),false));
document.addEventListener('click',event=>{
  const go=event.target.closest('[data-go]');if(go)navigate(go.dataset.go);
  const close=event.target.closest('[data-close]');if(close)$(`#${close.dataset.close}`).close();
  const rawButton=event.target.closest('[data-attempt-response]');if(rawButton)showAttemptResponse(Number(rawButton.dataset.attemptResponse));
  const account=event.target.closest('[data-account]');if(account)accountDetail(Number(account.dataset.account));
  const accountTest=event.target.closest('[data-account-test]');if(accountTest)accountTests.open(accountTest.dataset.accountTest);
  const request=event.target.closest('[data-request]');if(request)requestDetail(request.dataset.request);
  const related=event.target.closest('[data-related]');if(related){const setting=state.settings.find(s=>s.key===related.dataset.related);if(setting){selectGroup(setting.group);const row=$(`#row-${setting.key}`);row.scrollIntoView({behavior:matchMedia('(prefers-reduced-motion: reduce)').matches?'instant':'smooth',block:'center'});$(`[data-setting="${setting.key}"]`).focus({preventScroll:true});}}
});
$$('[data-group]').forEach(button=>button.addEventListener('click',()=>selectGroup(button.dataset.group)));
$('#settings-fields').addEventListener('input',event=>{const key=event.target.dataset.setting;if(!key)return;const setting=state.settings.find(s=>s.key===key);const value=setting.kind==='boolean'?event.target.checked:setting.kind==='number'?(event.target.value===''?null:Number(event.target.value)):event.target.value;state.draft[key]=value;event.target.classList.toggle('invalid',!validSetting(setting,value));updateDraftStatus();});
$('#reset-settings').addEventListener('click',()=>{state.draft=Object.fromEntries(state.settings.map(s=>[s.key,s.default]));renderSettings();toast('已填入默认值，点击保存并生效后应用。');});
$('#save-draft').addEventListener('click',async()=>{
 if(!state.settings.length||!settingsValid())return;
 if(state.demo){toast('演示模式无法修改服务，请先连接管理员。');return;}
 const button=$('#save-draft');button.disabled=true;
 try{
  const data=await api('/admin/config',{method:'PUT',body:JSON.stringify({revision:state.revision,values:state.draft})});
  installSettings(data);toast(data.settings.some(s=>s.pending)?'设置已保存，数据库连接池更改将在重启后生效。':'设置已保存并生效。');
 }catch(error){toast(error.message);if(error.code===409){showDetail('<h2>设置已在其他页面修改</h2><p>当前修改已保留。重新加载服务端配置后，再确认需要调整的项。</p><button class="button primary" id="reload-config">重新加载服务配置</button>','SETTINGS CONFLICT');$('#reload-config').onclick=async()=>{try{installSettings(await api('/admin/config'));$('#detail-dialog').close();}catch(e){toast(e.message);}};}}
 finally{button.disabled=false;}
});
$('#copy-settings').addEventListener('click',async()=>{if(!state.settings.length||!settingsValid())return;try{await navigator.clipboard.writeText(envText());toast('配置已复制，请合并到现有 .env。');}catch{showDetail('<h2>配置内容</h2><p>浏览器未允许访问剪贴板，可手动复制以下内容。</p><div class="detail-json"><pre></pre></div>','CONFIGURATION');$('#detail-content pre').textContent=envText();}});
$('#export-settings').addEventListener('click',()=>{if(!state.settings.length||!settingsValid())return;const url=URL.createObjectURL(new Blob([envText()],{type:'text/plain;charset=utf-8'}));const link=document.createElement('a');link.href=url;link.download='image-core-settings.env';link.click();setTimeout(()=>URL.revokeObjectURL(url),5000);toast('配置已导出。服务端已保存的设置优先于环境变量。');});
$('#connection-button').addEventListener('click',showConnection);$('#profile-button').addEventListener('click',showConnection);
$('#connect-form').addEventListener('submit',async event=>{
 event.preventDefault();const button=$('button[type="submit"]',event.target);button.disabled=true;$('#connect-error').textContent='';
 try{await api('/admin/session',{method:'POST',body:JSON.stringify({key:$('#admin-key').value})});$('#admin-key').value='';await connectSession();toast('登录成功，刷新页面会保持登录。');}
 catch(error){$('#connect-error').textContent=error.message;}finally{button.disabled=false;}
});
$('#refresh-button').addEventListener('click',()=>{if(!state.demo&&!state.connected)showConnection();else refreshMetrics();});$('#refresh-interval').addEventListener('change',resetTimer);
initAccountSelectionUI();
function initAccountSortUI(){
 const labels={score:'评分',verified_at:'最近校验成功',imported_at:'导入时间'};
 const render=()=>{$$('[data-account-sort]').forEach(button=>{const active=state.accountSort.field===button.dataset.accountSort;button.setAttribute('aria-label',`${labels[button.dataset.accountSort]}排序：${active?(state.accountSort.order==='asc'?'正序':'倒序'):'默认'}；点击切换`);button.setAttribute('aria-sort',active?(state.accountSort.order==='asc'?'ascending':'descending'):'none');button.querySelector('span').textContent=active?(state.accountSort.order==='asc'?'↑':'↓'):'↕';});};
 $$('[data-account-sort]').forEach(button=>button.addEventListener('click',()=>{const field=button.dataset.accountSort;if(state.accountSort.field!==field)state.accountSort={field,order:'asc'};else if(state.accountSort.order==='asc')state.accountSort.order='desc';else state.accountSort={field:'',order:''};loadList('accounts',true);render();}));
 render();
}
initAccountSortUI();
initAccountGroupsUI();
for(const kind of ['accounts','logs']){
  let debounce;
  $(`#${kind}-search`).addEventListener('input',()=>{if(kind==='accounts')resetAccountSelection();clearTimeout(debounce);debounce=setTimeout(()=>loadList(kind,true),350);});
  $(`#${kind}-search`).addEventListener('keydown',event=>{if(event.key==='Enter'){clearTimeout(debounce);loadList(kind,true);}});
  $(`#${kind}-status`).addEventListener('change',()=>{if(kind==='accounts')resetAccountSelection();loadList(kind,true);});
  if(kind==='accounts'){for(const id of ['accounts-route','accounts-plan','accounts-credentials-complete'])$(`#${id}`).addEventListener('change',()=>{resetAccountSelection();loadList('accounts',true);});}
  $(`#${kind}-refresh`).addEventListener('click',()=>loadList(kind,true));
  $(`#${kind}-prev`).addEventListener('click',()=>{if(state.lists[kind].page>0){state.lists[kind].page--;loadList(kind);}});
  $(`#${kind}-next`).addEventListener('click',()=>{const l=state.lists[kind];if(l.next){l.page++;l.cursors[l.page]=l.next;loadList(kind);}});
}
$('#help-button').addEventListener('click',()=>{showDetail(`<h2>接口使用说明</h2><p>生成与图片编辑都支持同步和异步调用。调用方重试时可发送 Idempotency-Key，避免重复生成。</p><div class="detail-grid"><div class="detail-item"><span>创建图片</span><strong class="mono">POST /v1/images/generations</strong></div><div class="detail-item"><span>图片编辑（multipart / JSON）</span><strong class="mono">POST /v1/images/edits</strong></div><div class="detail-item"><span>异步结果查询</span><strong class="mono">GET /v1/images/tasks/{task_id}</strong></div></div><div class="detail-json"><pre>Authorization: Bearer &lt;图片调用密钥&gt;\n\n{\n  "model": "gpt-image-2",\n  "prompt": "一只在窗边晒太阳的橘猫",\n  "n": 1,\n  "async": true,\n  "response_format": "url"\n}</pre></div><p>编辑可使用 multipart 上传 image/image[]，可选 mask/mask[]（PNG）；也可用 application/json 传 images: [{"image_url":"https://..."}]，可选 mask 同格式。JSON 参考图支持 HTTP(S) 地址或 data:image/...;base64,...，先下载或解码校验，再接纳任务。遮罩透明区域需要编辑，不透明区域保留。支持 prompt、n、async、response_format 等表单字段；negative_prompt、moderation、output_format 等额外参数会透传会话上游，是否生效由上游决定，不能覆盖系统会话和鉴权。上传大小与参考图数量可在设置调整。Key 并发 0 表示不限，排队和异步执行均计入在途名额。相同 Key、路径、Idempotency-Key 的相同请求复用任务，修改参数或图片返回 409；幂等保证受日志和图片保留策略约束。</p><h3>聊天、搜索与文件生成</h3><div class="detail-json"><pre>POST /v1/chat/completions
POST /v1/responses
POST /v1/search
POST /v1/messages
POST /v1/ppt/generations
POST /v1/psd/generations
POST /v1/svg/generations
GET /v1/editable-file-tasks/{id}</pre></div><p>聊天/Responses 仅支持文本，支持 stream:true SSE；/v1/search 传 prompt，返回 answer 和 sources。PPT/PSD/SVG 使用付费账号，传 prompt、可选 client_task_id 和 base64_images 数组（PSD 必填参考图）。文件任务状态为 queued/running/success/error，成功 result 包含 primary_url；PPT/PSD 另含 zip_url，SVG 无需 ZIP；按任务 ID 轮询，下载链接持有者可直接访问。文件结果取决于上游工具执行能力，不保证文件最终可编辑质量。</p><p>聊天与文件的并发/预算在「设置 → 聊天与文件生成」调整。独立执行名额仍共享账号槽位、下载、PoW 等资源。代理在「设置 → 代理设置」配置，支持全部直连或全部走代理，可批量填写并测试；同一会话保持所选代理，代理商仍需配置粘性出口。详情见项目 docs/chat-search-files-proxy.md。</p><p>管理员首次登录使用 CORE_ADMIN_KEY；后续可在「设置 → 访问与密钥」修改。图片调用 Key 也在该处管理，首次启动会导入 CORE_API_KEY。管理界面的可在线调整项可直接保存；数据库连接池更改在重启后生效。</p>`,'API REFERENCE');});
document.addEventListener('visibilitychange',()=>{if(!document.hidden){refreshMetrics();refreshJobs();}});
window.addEventListener('beforeunload',event=>{if(JSON.stringify(state.draft)!==state.saved&&state.settings.length){event.preventDefault();event.returnValue='';}});
setText('current-date',new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',month:'long',day:'numeric',weekday:'long'}).format(new Date()));
drawChart();navigate(location.hash.slice(1)||'overview',false);updateConnectionUI();

async function refreshJobs(){
 clearTimeout(state.jobsTimer);
 if(state.demo||!state.connected||document.hidden)return;
 try{
  const data=await api('/admin/jobs?scope=accounts');
  if(state.demo||!state.connected)return;
  const previousJobs=new Map((state.jobs||[]).map(job=>[job.id,job.status]));
  state.jobs=(data.items||[]).filter(j=>['import','push','verify','refresh_at','delete','move_group','delete_group','password_login','routing','enable','disable'].includes(j.kind));
  for(const job of state.jobs){
   const previous=state.notificationStatuses[job.id]??previousJobs.get(job.id);
   if(!isJobExecuting(job)&&(previous===undefined||previous!==job.status))state.notificationRead.delete(job.id);
   state.notificationStatuses[job.id]=job.status;
  }
  const statusKeys=Object.keys(state.notificationStatuses);
  for(const id of statusKeys.slice(0,Math.max(0,statusKeys.length-100)))delete state.notificationStatuses[id];
  saveNotificationState();renderNotifications();
  if(state.jobs.some(j=>!isJobExecuting(j)&&['running','pausing','stopping'].includes(previousJobs.get(j.id)))){if(state.page==='accounts'){resetAccountSelection();loadList('accounts',true);}refreshMetrics();}
  const openID=$('#detail-dialog').open&&$('#detail-content').dataset.jobId;
  let openJob=openID&&state.jobs.find(j=>j.id===openID);
  // 登录完成后可能立即退出最近 20 条，已打开的进度弹窗仍需更新到最终结果。
  if(openID&&!openJob&&['running','pausing','paused','stopping'].includes(state.notificationStatuses[openID]))openJob=await api('/admin/jobs/'+encodeURIComponent(openID));
  if(openJob&&$('#detail-dialog').open&&$('#detail-content').dataset.jobId===openID)showJob(openJob);
  state.jobsTimer=setTimeout(refreshJobs,state.jobs.some(isJobExecuting)?2000:10000);
 }catch(error){
  renderNotifications(error.message);
  if(!state.demo&&state.connected)state.jobsTimer=setTimeout(refreshJobs,10000);
 }
}
function saveNotificationState(){
 const readIds=[...state.notificationRead];
 if(readIds.length>200)state.notificationRead=new Set(readIds.slice(-200));
 try{localStorage.setItem(notificationStorageKey,JSON.stringify({read:[...state.notificationRead],statuses:state.notificationStatuses}));}catch{}
}
function markNotificationRead(id){state.notificationRead.add(id);saveNotificationState();renderNotifications();}
function isPinnedLoginNotification(job){return job.kind==='password_login'&&['running','pausing','paused','stopping'].includes(job.status);}
function isJobExecuting(job){return job.status==='running'||job.kind==='password_login'&&['pausing','stopping'].includes(job.status);}
function jobStatusText(job){return ({running:'进行中',pausing:'暂停中',paused:'已暂停',stopping:'停止中',stopped:'已停止',completed:'已完成',failed:'已中断',interrupted:'已中断'})[job.status]||job.status;}
function loginJobButtons(j){
 if(j.kind!=='password_login'||!j.login_control)return '';
 const button=(action,label,danger=false)=>`<button class="button ${danger?'danger-button':'primary'}" data-login-job-action="${action}" data-login-job-id="${escapeHTML(j.id)}">${label}</button>`;
 return '<div class="account-actions">'+(j.status==='running'?button('pause','暂停任务'):j.status==='paused'?button('resume','继续执行'):'')+(['running','pausing','paused'].includes(j.status)?button('stop','停止任务',true):'')+'</div>';
}
async function submitLoginJobAction(id,action,button){
 if(button.disabled||!state.connected||state.demo)return;
 const session=state.sessionVersion;button.disabled=true;
 try{const job=await api('/admin/jobs/'+encodeURIComponent(id)+'/'+action,{method:'POST',body:'{}'});if(state.sessionVersion!==session)return;showJob(job);await refreshJobs();}
 catch(error){if(state.sessionVersion===session)toast(error.message);}
 finally{if(button.isConnected)button.disabled=false;}
}
function confirmStopLoginJob(id){
 const session=state.sessionVersion;
 showDetail('<h2>停止账号密码登录任务？</h2><p>已完成的入池结果会保留，剩余账号不再处理。正在保存的凭据会先安全落库。</p><p>停止后无法继续此任务，需要重新创建任务。</p><div class="account-actions"><button class="button danger-button" id="login-job-confirm-stop">确认停止任务</button><button class="button" id="login-job-cancel-stop">返回任务</button></div>','STOP LOGIN TASK');
 $('#login-job-confirm-stop').onclick=event=>{if(state.sessionVersion===session)submitLoginJobAction(id,'stop',event.target);};
 $('#login-job-cancel-stop').onclick=async()=>{try{const job=await api('/admin/jobs/'+encodeURIComponent(id));if(state.sessionVersion===session)showJob(job);}catch(e){if(state.sessionVersion===session)toast(e.message);}};
}
function orderedNotifications(jobs){return [...(jobs||[])].sort((a,b)=>Number(isPinnedLoginNotification(b))-Number(isPinnedLoginNotification(a))||(Date.parse(b.created_at)||0)-(Date.parse(a.created_at)||0));}
function renderNotifications(error=''){
 const jobs=orderedNotifications(state.jobs);
 const unread=jobs.filter(job=>!isJobExecuting(job)&&!state.notificationRead.has(job.id)).length;
 $('#notification-dot').classList.toggle('hidden',unread===0);
 $('#notification-unread-count').textContent=unread?`${count(unread)} 条未读`:'暂无未读';
 $('#notifications-read-all').disabled=unread===0;
 const label=job=>job.kind==='enable'?'批量启用账号':job.kind==='disable'?'批量停用账号':job.kind==='routing'?'批量修改线路/套餐':job.kind==='password_login'?'账号密码登录':job.kind==='push'?'账号推送':job.kind==='import'?'账号导入':job.kind==='move_group'?'移动账号分组':job.kind==='delete_group'?'删除分组并移动账号':job.kind==='delete'?'批量删除账号':job.kind==='refresh_at'?'刷新 AT':'刷新额度';
 const status=job=>jobStatusText(job)+(isPinnedLoginNotification(job)?' · 置顶':'');
 const summary=job=>job.kind==='enable'||job.kind==='disable'?`已${job.kind==='enable'?'启用':'停用'} ${count(job.succeeded)} · 失败 ${count(job.failed)}`:job.kind==='routing'?`已修改 ${count(job.succeeded)} · 失败 ${count(job.failed)}`:job.kind==='password_login'?`登录入池成功 ${count(job.succeeded)} · 等待验证 ${count(job.waiting||0)} · 失败 ${count(job.failed)}`:job.kind==='verify'?`额度刷新成功 ${count(job.succeeded)} · 失败 ${count(job.failed)}`:job.kind==='refresh_at'?`AT 刷新成功 ${count(job.succeeded)} · 失败 ${count(job.failed)}`:job.kind==='move_group'||job.kind==='delete_group'?`已移动 ${count(job.succeeded)} · 失败 ${count(job.failed)}`:job.kind==='delete'?`已删除 ${count(job.succeeded)} · 失败 ${count(job.failed)}`:`新增 ${count(job.imported)} · 重复 ${count(job.duplicates)} · 归属冲突 ${count(job.group_conflicts||0)} · 失败 ${count(job.failed)}`;
 $('#notification-list').innerHTML=error?`<div class="notification-empty">通知暂时无法加载：${escapeHTML(error)}</div>`:jobs.map(job=>`<article class="notification-item ${!isJobExecuting(job)&&!state.notificationRead.has(job.id)?'is-unread':''}"><div class="notification-copy"><strong>${label(job)} · ${status(job)}</strong><span>${count(job.processed)} / ${count(job.total)} 条 · ${summary(job)}</span><time>${escapeHTML(date(job.updated_at))}</time></div><button class="text-button" data-notification-job="${escapeHTML(job.id)}">查看 ${icon('chevron')}</button></article>`).join('')||'<div class="notification-empty">暂无任务通知</div>';
}
function markAllNotificationsRead(){for(const job of state.jobs||[])if(!isJobExecuting(job))state.notificationRead.add(job.id);saveNotificationState();renderNotifications();}
function showJob(j){
 const existing=(state.jobs||[]).some(job=>job.id===j.id);
 if(existing)state.jobs=state.jobs.map(job=>job.id===j.id?j:job);
 else if(isPinnedLoginNotification(j))state.jobs=[j,...(state.jobs||[])];
 state.notificationStatuses[j.id]=j.status;state.notificationRead.add(j.id);saveNotificationState();renderNotifications();
 const fields=[['状态',jobStatusText(j)],['已处理',`${j.processed} / ${j.total}`],...(j.kind==='enable'||j.kind==='disable'?[[j.kind==='enable'?'已启用':'已停用',j.succeeded]]:j.kind==='routing'?[['已修改',j.succeeded]]:j.kind==='password_login'?[['登录入池成功',j.succeeded],['等待额外验证',j.waiting||0],...(j.login_control?[["正在执行",j.active||0],["剩余未执行",j.pending||0],["已取消",j.cancelled||0],["暂停时间",date(j.paused_at)],["停止时间",date(j.stopped_at)]]:[])]:j.kind==='verify'?[['额度刷新成功',j.succeeded]]:j.kind==='refresh_at'?[['AT 刷新成功',j.succeeded]]:j.kind==='move_group'||j.kind==='delete_group'?[['已移动',j.succeeded]]:j.kind==='delete'?[['已删除',j.succeeded]]:[['新增',j.imported],['重复',j.duplicates]]),['归属冲突（保留原组）',j.group_conflicts||0],['失败',j.failed]];
 const title=j.kind==='enable'?'批量启用账号':j.kind==='disable'?'批量停用账号':j.kind==='routing'?'批量修改线路/套餐':j.kind==='password_login'?'账号密码登录':j.kind==='push'?'账号推送':j.kind==='import'?'账号导入':j.kind==='move_group'?'移动账号分组':j.kind==='delete_group'?'删除分组并移动账号':j.kind==='delete'?'批量删除账号':j.kind==='refresh_at'?'刷新 AT':'刷新额度';
 showDetail(`<h2>${title}进度</h2><p>关闭弹窗后任务继续运行，可从账号池页面查看进度。</p><div class="detail-grid">${fields.map(([label,value])=>`<div class="detail-item"><span>${label}</span><strong>${typeof value==='string'?escapeHTML(value):count(value)}</strong></div>`).join('')}</div>${j.message?`<p class="detail-error">${escapeHTML(j.message)}</p>`:''}${loginJobButtons(j)}<h3>处理明细</h3><p class="small muted">最多保留前 100 条失败或等待验证的原因。</p><div class="job-errors">${(j.errors||[]).map(e=>`<div class="job-error-item"><strong>${escapeHTML(e.email||e.account_id||'账号格式错误')}</strong><br>${escapeHTML(e.message)}</div>`).join('')||'<p>暂未记录失败。</p>'}</div><button class="button" data-job="${escapeHTML(j.id)}">刷新详情</button>${isJobExecuting(j)?'':'<button class="button" id="job-refresh-list">刷新账号列表</button>'}${j.kind==='password_login'?'<button class="button" id="job-login-records">查看登录记录</button>':''}`,'BACKGROUND TASK');
 $('#detail-content').dataset.jobId=j.id;
 $('#job-login-records')?.addEventListener('click',()=>showPasswordLoginRecords());
 $('#job-refresh-list')?.addEventListener('click',()=>{$('#detail-dialog').close();loadList('accounts',true);refreshMetrics();});
}
function renderAccountImportPreview(target,data){
 const formats=Object.keys(data.formats||{}).join(' / ');
 const errors=(data.errors||[]).map(item=>`<li>第 ${count(item.index)} 条：${escapeHTML(item.message)}</li>`).join('');
 target.innerHTML=`<div class="import-preview-heading"><strong>${data.invalid?'解析完成，存在无效账号':'解析成功'}</strong><span>${escapeHTML(formats)}</span></div><div class="import-preview-counts"><span>识别 <b>${count(data.total)}</b> 个账号</span><span>有效 <b>${count(data.valid)}</b></span><span>无效 <b>${count(data.invalid)}</b></span><span>Web <b>${count(data.routes?.web||0)}</b></span><span>Codex <b>${count(data.routes?.codex||0)}</b></span></div>${errors?`<details class="import-preview-errors"><summary>查看解析错误（最多显示 20 条）</summary><ul>${errors}</ul></details>`:''}`;
}
// A preview is read-only. Its exact input is retained in this dialog only, so
// submit cannot accidentally send another file while a stale preview completes.
function accountImportPreview({target,button,read,onResult,allowPartial=false}){
 let revision=0,timer=null,result=null,inflight=null,submitting=false;
 const sessionVersion=state.sessionVersion;
 const current=()=>target.isConnected&&$('#detail-dialog').open&&sessionVersion===state.sessionVersion;
 const permitted=data=>data.valid>0&&(allowPartial||data.invalid===0);
 const sync=()=>{if(button.isConnected)button.disabled=submitting||!result||result.revision!==revision||!permitted(result.data);};
 async function execute(version){
  try{
   const request=await read();
   if(version!==revision||!current())return null;
   const data=await api(request.path,{method:'POST',body:request.body,timeout:300000});
   if(version!==revision||!current())return null;
   result={revision:version,data,request};renderAccountImportPreview(target,data);onResult?.(data);sync();return result;
  }catch(error){
   if(version===revision&&current()){result=null;target.textContent=error.message;sync();}
   return null;
  }
 }
 function run(){
  if(inflight?.revision===revision)return inflight.promise;
  const version=revision;
  // Let an earlier upload finish before sending the latest edited input.
  const preceding=inflight?.promise;
  const promise=Promise.resolve(preceding).then(()=>version===revision&&current()?execute(version):null);
  inflight={revision:version,promise};return promise;
 }
 function invalidate(delay=400){
  revision++;result=null;clearTimeout(timer);sync();target.textContent='正在解析账号内容…';
  timer=setTimeout(()=>{if(current())run();},delay);
 }
 sync();
 return {invalidate,busy(value){submitting=value;sync();},async ensure(){
  clearTimeout(timer);const version=revision;
  const ready=result?.revision===version?result:await run();
  if(!current()||revision!==version)throw new Error('账号内容已变化，请等待重新解析后再提交。');
  if(!ready||!permitted(ready.data))throw new Error('请先提供可正确解析的账号内容。');
  return ready;
 }};
}

async function showImport(){
 if(state.demo||!state.connected){toast('请先连接真实服务再导入账号。');return;}
 const limit=Number(state.settings.find(item=>item.key==='CORE_IMPORT_MAX_MIB')?.value)||128;
 await loadAccountGroups();
 showDetail(`<h2>导入账号</h2><div class="oauth-methods"><span class="badge neutral">JSON 导入</span><button class="button" id="import-oauth" type="button">授权添加账号</button><button class="button" id="import-password" type="button">账号密码导入</button><button class="text-button" id="import-login-records" type="button">登录记录</button></div><div class="oauth-fields"><div><label class="form-label" for="import-group">目标分组</label><select class="group-input" id="import-group">${accountGroupOptions(accountGroupState.selected||'ungrouped')}<option value="">按导出文件中的分组恢复（无分组则未分组）</option></select></div><div><label class="form-label" for="import-route">账号线路</label><select class="group-input" id="import-route"><option value="auto">自动识别（保留各账号线路）</option><option value="web">Web</option><option value="codex">Codex</option></select></div></div><p class="small muted" id="import-route-note">解析后会自动显示识别出的线路；混合文件默认保留各账号线路，也可手动统一指定。</p><p>支持 CPA 单账号、Sub2API 多账号、普通账号数组及 data 包装。保存完整凭据和原始账号元数据；每批提交 100 条，关闭弹窗后继续导入。</p><label class="form-label" for="import-file">选择 JSON 文件（最大 ${limit} MiB，可在设置修改）</label><input class="file-input" id="import-file" type="file" accept=".json,application/json"><textarea class="import-text" id="import-data" placeholder="粘贴 CPA / Sub2API / 账号 JSON" aria-label="账号 JSON"></textarea><section class="import-preview" id="import-preview" role="status" aria-live="polite">选择文件或粘贴内容后，显示识别结果。</section><p class="small muted">预览只解析，不导入、不远程登录或校验账号。识别数量是文件中的记录数，不是最终新增数量。无效记录会在导入结果中报错；修改线路不转换 AT/RT。已有重复身份仍沿用原号池线路与凭据，可在账号池中单独修改。</p><div id="import-error" class="form-error" role="alert"></div><button class="button primary" id="import-submit" disabled>开始导入</button>`,'IMPORT ACCOUNTS');
 $('#import-oauth').onclick=showAccountAuthorization;$('#import-password').onclick=showPasswordLogin;$('#import-login-records').onclick=()=>showPasswordLoginRecords();
 let selectedFile=null,manualRoute=false;
 const route=$('#import-route'),button=$('#import-submit'),error=$('#import-error');
 const routeNote=()=>{$('#import-route-note').textContent=route.value==='auto'?'保留各账号自动识别出的线路；无线路标识的普通 Token 账号默认 Web。':`本次新导入账号统一使用 ${route.value==='web'?'Web':'Codex'} 线路；只修改线路标记，不转换 AT/RT。`;};
 const preview=accountImportPreview({target:$('#import-preview'),button,allowPartial:true,read:async()=>{
  const text=$('#import-data').value.trim(),body=text||selectedFile;
  if(!body)throw new Error('请选择文件或粘贴账号 JSON。');
  if((typeof body==='string'?new Blob([body]).size:body.size)>limit*1024*1024)throw new Error(`内容超过 ${limit} MiB`);
  return {path:'/admin/accounts/import/preview',body};
 },onResult:data=>{if(!manualRoute){route.value=data.suggested_route||'auto';routeNote();}}});
 const changed=()=>{manualRoute=false;route.value='auto';error.textContent='';routeNote();preview.invalidate();};
 route.onchange=()=>{manualRoute=true;routeNote();};
 $('#import-file').onchange=event=>{selectedFile=event.target.files[0]||null;$('#import-data').value='';changed();};
 $('#import-data').oninput=changed;
 button.onclick=async()=>{preview.busy(true);error.textContent='';try{
  const ready=await preview.ensure();
  const job=await api('/admin/accounts/import?'+new URLSearchParams({group_id:$('#import-group').value,route:route.value}),{method:'POST',body:ready.request.body,timeout:300000});
  selectedFile=null;showJob(job);await refreshJobs();await loadList('accounts',true);
 }catch(e){if(error.isConnected)error.textContent=e.message;else toast(e.message);}finally{preview.busy(false);}};
}

async function showPasswordLogin(){
 const sessionVersion=state.sessionVersion;
 if(!state.connected){showConnection();return;}
 await loadAccountGroups();
 const concurrency=3;
 showDetail(`<h2>账号密码导入</h2><div class="oauth-methods"><button class="text-button" id="password-back" type="button">返回导入</button><button class="text-button" id="password-records" type="button">登录记录</button><span class="badge neutral">Web / Codex 授权</span></div><p>后台使用邮箱、密码和可选的 2FA 长期密钥登录，按所选线路获取对应的 AT、RT 后加入号池。需要额外邮箱或手机号验证时会结束本次处理并保留记录，不占用登录并发。需要时手动重试或点击浏览器授权即可。</p><form id="password-login-form"><div class="oauth-fields"><div><label class="form-label" for="password-mode">导入方式</label><select class="group-input" id="password-mode"><option value="single">单个账号</option><option value="batch">批量 JSON / TXT</option></select></div><div><label class="form-label" for="password-route">授权线路</label><select class="group-input" id="password-route"><option value="codex">Codex 账号</option><option value="web">Web 账号</option></select></div><div><label class="form-label" for="password-group">目标分组</label><select class="group-input" id="password-group">${accountGroupOptions(accountGroupState.selected||'ungrouped')}</select></div></div><div id="password-single"><label class="form-label" for="password-email">账号邮箱</label><input class="key-input" id="password-email" type="email" autocomplete="off" required><label class="form-label" for="password-value">账号密码</label><input class="key-input" id="password-value" type="password" autocomplete="new-password" required><label class="form-label" for="password-totp">2FA 长期密钥（选填）</label><input class="key-input" id="password-totp" type="password" autocomplete="off" placeholder="Base32 密钥或 otpauth:// 地址，不是 6 位验证码"></div><div id="password-batch" class="hidden"><label class="form-label" for="password-json">账号 JSON / TXT 文件</label><input id="password-file" type="file" accept=".json,.txt,application/json,text/plain"><label class="form-label" for="password-json">或粘贴 JSON / TXT</label><textarea class="import-text" id="password-json" rows="7" spellcheck="false" autocomplete="off" placeholder='[{"email":"you@example.com","password":"密码","totp_secret":"2FA长期密钥"}]'></textarea><p class="small muted">TXT 每行：邮箱----密码----2FA密钥（可选）----附加字段（可选）。自动跳过导出标题和表头；附加字段及原始账号行完整保存。</p></div><div class="oauth-fields"><div><label class="form-label" for="password-concurrency">登录并发</label><input class="group-input" id="password-concurrency" type="number" min="1" step="1" value="${concurrency}" required></div><div><label class="form-label" for="password-timeout">单账号超时（秒）</label><input class="group-input" id="password-timeout" type="number" min="1" step="1" value="180" required></div></div><p class="small muted">凭据会保存在服务数据库中；不会写入浏览器本地存储。登录成功不代表已通过生图验收。已有同线路账号更新凭据，保留分组和手动停用状态；不会自动覆盖另一条线路的凭据。本批所选线路统一应用于 JSON / TXT 账号。</p><section class="import-preview" id="password-preview" role="status" aria-live="polite">填写账号或选择文件后，显示识别结果。</section><div id="password-error" class="form-error" role="alert"></div><button class="button primary" type="submit" id="password-submit" disabled>后台登录并入池</button></form>`,'PASSWORD LOGIN');
 $('#password-back').onclick=showImport;$('#password-records').onclick=()=>showPasswordLoginRecords();
 const form=$('#password-login-form'),mode=$('#password-mode'),button=$('#password-submit'),error=$('#password-error');
 const read=async()=>{
  let payload;
  if(mode.value==='single'){
   if(!$('#password-email').value||!$('#password-value').value)throw new Error('请填写账号邮箱和密码。');
   payload={accounts:[{email:$('#password-email').value,password:$('#password-value').value,totp_secret:$('#password-totp').value}]};
  }else{
   const file=$('#password-file').files[0],limit=(Number(state.settings.find(item=>item.key==='CORE_IMPORT_MAX_MIB')?.value)||128)*1024*1024;
   if(file&&file.size>limit)throw new Error('文件超过账号导入大小限制');
   const pasted=$('#password-json').value,text=pasted.trim()?pasted:(file?await file.text():'');
   if(!text)throw new Error('请选择文件或粘贴 JSON / TXT');
   if(new Blob([text]).size>limit)throw new Error('内容超过账号导入大小限制');
   payload={accounts_text:text,source_filename:pasted.trim()?'':file?.name||''};
  }
  payload.route=$('#password-route').value;
  return {path:'/admin/accounts/password-login/preview',payload,body:JSON.stringify(payload)};
 };
 const preview=accountImportPreview({target:$('#password-preview'),button,read});
 mode.onchange=()=>{const batch=mode.value==='batch';$('#password-single').classList.toggle('hidden',batch);$('#password-batch').classList.toggle('hidden',!batch);$('#password-email').required=!batch;$('#password-value').required=!batch;error.textContent='';preview.invalidate(0);};
 for(const id of ['password-email','password-value','password-totp','password-json'])$('#'+id).oninput=()=>{error.textContent='';preview.invalidate();};
 $('#password-file').onchange=()=>{$('#password-json').value='';error.textContent='';preview.invalidate(0);};
 $('#password-route').onchange=()=>preview.invalidate(0);
 form.onsubmit=async event=>{
  event.preventDefault();if(!form.reportValidity())return;
  preview.busy(true);error.textContent='';
  try{
   const ready=await preview.ensure();
   const job=await api('/admin/accounts/password-login',{method:'POST',body:JSON.stringify({...ready.request.payload,group_id:$('#password-group').value,concurrency:Number($('#password-concurrency').value),timeout_seconds:Number($('#password-timeout').value)}),timeout:60000});
   if(state.sessionVersion!==sessionVersion)return;
   form.reset();if(form.isConnected&&$('#detail-dialog').open)showJob(job);else toast('账号登录任务已启动，可从通知中心查看进度');await refreshJobs();
  }catch(e){if(error.isConnected)error.textContent=e.message;else toast(e.message);}finally{preview.busy(false);}
 };
}

async function showPasswordLoginRecords(before='',history=[]){
 if(!state.connected){showConnection();return;}
 const sessionVersion=state.sessionVersion;
 try{
  const data=await api('/admin/accounts/password-login?'+new URLSearchParams({before}));
  if(sessionVersion!==state.sessionVersion)return;
  const statuses={pending:'等待执行',running:'登录中',credentials_ready:'凭据待入池',succeeded:'已入池',waiting_verification:'等待额外验证',failed:'登录失败',interrupted:'已中断',cancelled:'已取消'};
  showDetail(`<h2>账号登录记录</h2><p>显示处理阶段和结果，不展示密码、2FA 密钥或 Token。重试已取得凭据的任务会直接重新保存；重新登录已成功的账号，请回到账号密码导入重新提交。</p><div class="account-actions"><button class="button" id="login-records-new">账号密码导入</button><button class="button" id="login-records-oauth">浏览器授权</button><button class="button" id="login-records-refresh">刷新记录</button></div><div class="table-scroll" id="login-records-table"><table><thead><tr><th>账号 / 线路 / 分组</th><th>状态 / 阶段</th><th>处理结果</th><th>更新时间</th><th>操作</th></tr></thead><tbody>${(data.items||[]).map(item=>`<tr><td>${escapeHTML(item.email)}<div class="small muted">${item.route==='web'?'Web':'Codex'} · ${escapeHTML(accountGroupState.items?.find(g=>g.id===item.group_id)?.name||item.group_id)} · ${item.has_totp?'已配置 2FA':'无 2FA'}</div></td><td>${escapeHTML(statuses[item.status]||item.status)}<div class="small muted">${escapeHTML(item.stage||'—')}</div></td><td>${escapeHTML(item.message||'—')}</td><td>${date(item.updated_at)}</td><td><button class="text-button" data-login-retry="${escapeHTML(item.id)}" ${['pending','running','succeeded'].includes(item.status)?'disabled':''}>重试</button><button class="text-button" data-login-delete="${escapeHTML(item.id)}" ${['pending','running'].includes(item.status)?'disabled':''}>删除记录</button></td></tr>`).join('')||'<tr><td colspan="5">暂无记录</td></tr>'}</tbody></table></div><div class="account-actions"><button class="button" id="login-records-prev" ${history.length?'':'disabled'}>上一页</button><button class="button" id="login-records-next" ${data.next_cursor?'':'disabled'}>下一页</button></div><p class="small muted">“等待额外验证”已结束该次自动登录，不会持续重试或打开浏览器等待，可暂不处理。浏览器授权由你点击后开始新的流程。删除记录会移除该记录保存的凭据副本，不会删除号池中的账号。</p><div id="login-records-error" class="form-error" role="alert"></div>`,'LOGIN RECORDS');
  const table=$('#login-records-table');
  $('#login-records-new').onclick=showPasswordLogin;$('#login-records-oauth').onclick=showAccountAuthorization;
  $('#login-records-refresh').onclick=()=>showPasswordLoginRecords(before,history);
  $('#login-records-prev').onclick=()=>showPasswordLoginRecords(history[history.length-1],history.slice(0,-1));
  $('#login-records-next').onclick=()=>showPasswordLoginRecords(data.next_cursor,[...history,before]);
  table.onclick=async event=>{
   const button=event.target.closest('[data-login-retry],[data-login-delete]');if(!button)return;button.disabled=true;
   try{
    if(button.dataset.loginRetry){const job=await api('/admin/accounts/password-login',{method:'POST',body:JSON.stringify({ids:[button.dataset.loginRetry]})});showJob(job);refreshJobs();}
    else{await api('/admin/accounts/password-login/'+encodeURIComponent(button.dataset.loginDelete),{method:'DELETE'});await showPasswordLoginRecords(before,history);}
   }catch(e){if($('#login-records-error'))$('#login-records-error').textContent=e.message;else toast(e.message);}finally{if(button.isConnected)button.disabled=false;}
  };
  if((data.items||[]).some(item=>['pending','running','credentials_ready'].includes(item.status)))setTimeout(()=>{if(table.isConnected&&$('#detail-dialog').open&&state.sessionVersion===sessionVersion)showPasswordLoginRecords(before,history);},2000);
 }catch(e){toast(e.message);}
}

async function showAccountAuthorization(){
 if(!state.connected){showConnection();return;}
 await loadAccountGroups();
 if(accountOAuthDraft&&Date.parse(accountOAuthDraft.expires_at)<=Date.now())accountOAuthDraft=null;
 const draft=accountOAuthDraft;
 showDetail(`<h2>授权添加账号</h2><div class="oauth-methods"><button class="text-button" id="oauth-json" type="button">返回 JSON 导入</button><span class="badge neutral">浏览器授权</span></div><p>在上游登录页面输入账号密码并完成验证码或 MFA。授权成功后，本服务兑换 AT、RT 和 ID Token，再加入号池。</p><form id="account-oauth-form"><div class="oauth-fields"><div><label class="form-label" for="oauth-route">账号线路</label><select class="group-input" id="oauth-route"><option value="web">Web 账号</option><option value="codex">Codex 账号</option></select></div><div><label class="form-label" for="oauth-group">目标分组</label><select class="group-input" id="oauth-group">${accountGroupOptions(draft?.group_id||accountGroupState.selected||'ungrouped')}</select></div></div><label class="form-label" for="oauth-email">账号邮箱（选填）</label><input id="oauth-email" class="key-input" type="email" placeholder="you@example.com" autocomplete="email"><p id="oauth-route-note" class="small muted"></p><div class="oauth-actions"><button class="button primary" id="oauth-start" type="button">生成授权链接</button><button class="text-button hidden" id="oauth-restart" type="button">重新授权</button></div><section id="oauth-session" class="oauth-session hidden" aria-label="完成账号授权"><h3>1. 打开授权页并登录</h3><div class="oauth-actions"><a class="button primary" id="oauth-open" target="_blank" rel="noopener noreferrer">打开登录页</a><button class="button" id="oauth-copy" type="button">复制授权链接</button></div><label class="form-label" for="oauth-url">授权链接</label><textarea id="oauth-url" class="key-input oauth-url" rows="2" readonly spellcheck="false"></textarea><p class="small muted" id="oauth-expires"></p><h3>2. 粘贴登录后的完整回调地址</h3><p class="small muted" id="oauth-callback-note"></p><label class="form-label" for="oauth-callback">回调地址</label><textarea id="oauth-callback" class="import-text oauth-callback" rows="4" placeholder="登录完成后复制浏览器地址栏中的完整地址，包含 code 和 state" spellcheck="false" autocomplete="off"></textarea><p class="small muted">同一次授权使用本页生成的链接。回调地址含一次性授权码，请勿分享。</p><button class="button primary" id="oauth-finish" type="submit">完成授权并导入</button></section><div id="oauth-error" class="form-error" role="alert"></div></form>`,'AUTHORIZE ACCOUNT');
 const form=$('#account-oauth-form'),route=$('#oauth-route'),group=$('#oauth-group'),email=$('#oauth-email'),start=$('#oauth-start'),restart=$('#oauth-restart'),error=$('#oauth-error');
 const sessionVersion=state.sessionVersion;
 const current=()=>form.isConnected&&state.sessionVersion===sessionVersion;
 const describe=()=>{$('#oauth-route-note').textContent=route.value==='codex'?'使用 Codex OAuth 授权；导入后标记为 Codex 线路。账号能否生图由上游权限决定。':'使用 Web OAuth 授权；导入后标记为 Web 线路。';};
 const renderSession=session=>{
  route.value=session.route;group.value=session.group_id;
  route.disabled=true;group.disabled=true;email.disabled=true;
  start.classList.add('hidden');restart.classList.remove('hidden');$('#oauth-session').classList.remove('hidden');
  $('#oauth-open').href=session.authorize_url;$('#oauth-url').value=session.authorize_url;
  $('#oauth-expires').textContent='授权有效期 10 分钟，截止 '+date(session.expires_at)+'；服务重启后需重新生成。';
  $('#oauth-callback-note').textContent=session.route==='codex'?'登录后会跳转到 http://localhost:1455/auth/callback。即使浏览器显示无法连接，也请复制完整地址返回本页；无需开放服务器的 1455 端口。':'登录后会跳转到 https://platform.openai.com/auth/callback。即使回调页面显示错误，也可复制包含 code 和 state 的完整地址返回本页。';
  $('#oauth-callback').value=session.callback||'';describe();
 };
 $('#oauth-json').onclick=showImport;route.onchange=describe;describe();if(draft)renderSession(draft);
 start.onclick=async()=>{
  if(!form.reportValidity())return;
  start.disabled=true;error.textContent='';
  try{
   const session=await api('/admin/accounts/oauth/start',{method:'POST',body:JSON.stringify({email_hint:email.value.trim(),route:route.value,group_id:group.value})});
   if(state.sessionVersion!==sessionVersion)return;
   accountOAuthDraft={...session,callback:''};if(current())renderSession(accountOAuthDraft);
  }catch(e){if(current())error.textContent=e.message;}finally{if(current())start.disabled=false;}
 };
 restart.onclick=async()=>{
  restart.disabled=true;error.textContent='';
  try{
   if(accountOAuthDraft)await api('/admin/accounts/oauth/'+encodeURIComponent(accountOAuthDraft.session_id),{method:'DELETE'});
   if(state.sessionVersion!==sessionVersion)return;
   accountOAuthDraft=null;if(current())await showAccountAuthorization();
  }catch(e){if(current())error.textContent=e.message;}finally{if(restart.isConnected)restart.disabled=false;}
 };
 $('#oauth-copy').onclick=async()=>{try{await navigator.clipboard.writeText($('#oauth-url').value);toast('已复制授权链接');}catch{$('#oauth-url').focus();$('#oauth-url').select();toast('请手动复制已选中的授权链接');}};
 $('#oauth-callback').oninput=event=>{if(accountOAuthDraft)accountOAuthDraft.callback=event.target.value;};
 form.onsubmit=async event=>{
  event.preventDefault();error.textContent='';
  if(!accountOAuthDraft){error.textContent='请先生成授权链接';return;}
  const callback=$('#oauth-callback').value.trim();if(!callback){error.textContent='请粘贴完整回调地址';return;}
  const button=$('#oauth-finish');button.disabled=true;restart.disabled=true;button.textContent='正在兑换凭据并提交导入…';
  try{
   const job=await api('/admin/accounts/oauth/finish',{method:'POST',body:JSON.stringify({session_id:accountOAuthDraft.session_id,callback}),timeout:60000});
   if(state.sessionVersion!==sessionVersion)return;
   accountOAuthDraft=null;if(current())showJob(job);
   await refreshJobs();await loadList('accounts',true);
  }catch(e){if(current())error.textContent=e.message;}
  finally{if(button.isConnected){button.disabled=false;button.textContent='完成授权并导入';restart.disabled=false;}}
 };
}

async function showAccountPush(){
 if(!state.connected){showConnection();return;}
 try{await loadAccountGroups();const data=await api('/admin/account-push/keys');renderPushKeys(data);}catch(error){toast(error.message);}
}
$('#accounts-push').addEventListener('click',showAccountPush);
async function startVerification(ids,all=false){
 if(state.demo||!state.connected){toast('请先连接真实服务再校验账号。');return;}
 const payload=ids&&!Array.isArray(ids)&&typeof ids==='object'?ids:all?{all:true}:{ids};
 const job=await api('/admin/accounts/verify',{method:'POST',body:JSON.stringify(payload)});showJob(job);refreshJobs();
}
async function startTokenRefresh(selection,all=false){
 if(state.demo||!state.connected){toast('请先连接真实服务再刷新 AT。');return;}
 const payload=selection&&!Array.isArray(selection)&&typeof selection==='object'?selection:all?{all:true}:{ids:selection};
 const job=await api('/admin/accounts/refresh-token',{method:'POST',body:JSON.stringify(payload)});showJob(job);refreshJobs();
}
$('#accounts-export').addEventListener('click',()=>{
 if(state.demo){toast('演示模式不导出账号。');return;}if(!state.connected){showConnection();return;}
 showDetail('<h2>导出账号</h2><label class="form-label" for="account-export-format">导出格式</label><select class="group-input" id="account-export-format"><option value="json">完整账号数据（JSON）</option><option value="credentials_txt">账密2FA（TXT）</option></select><p class="small muted">账密2FA 格式为邮箱----密码----2FA，每行一个账号。只导出三项都存在且不含分隔符/换行的记录；密文不会解密导出。导出结果遵循当前分组和筛选条件。</p><div class="form-error" id="account-export-error" role="alert"></div><button class="button primary" id="account-export-start">导出并下载</button>','EXPORT ACCOUNTS');
 $('#account-export-start').onclick=async event=>{
  const button=event.currentTarget,format=$('#account-export-format').value;button.disabled=true;button.textContent='正在导出…';
  try{
   const params=new URLSearchParams({q:$('#accounts-search').value.trim(),status:$('#accounts-status').value,group_id:accountGroupState.selected,route:$('#accounts-route').value,plan:$('#accounts-plan').value,credentials_complete:$('#accounts-credentials-complete').value,imported_from:$('#accounts-imported-from').value,imported_to:$('#accounts-imported-to').value,format});
   const response=await adminFetch('/admin/accounts/export?'+params,{timeout:300000});
   if(!response.ok)throw new Error(`账号导出失败（${response.status}）`);
   const blob=await response.blob(),url=URL.createObjectURL(blob),extension=format==='credentials_txt'?'txt':'json',prefix=format==='credentials_txt'?'accounts-credentials':'accounts-full';
   const link=document.createElement('a');link.href=url;link.download=`${prefix}-${new Date().toISOString().slice(0,10)}.${extension}`;link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);toast(format==='credentials_txt'?'账密2FA TXT 已导出。':'完整账号 JSON 已导出。');
  }catch(error){$('#account-export-error').textContent=error.message||'账号导出失败。';}finally{if(button.isConnected){button.disabled=false;button.textContent='导出并下载';}}
 };
});
$('#accounts-import').addEventListener('click',showImport);
$('#accounts-verify-all').addEventListener('click',()=>{
 if(state.demo||!state.connected){toast('请先连接真实服务再校验账号。');return;}
 showDetail('<h2>刷新当前筛选账号额度</h2><p>使用当前 AT 查询上游账号信息并更新额度。若 AT 过期或被拒绝，系统可能自动使用 RT 刷新 AT 后重试。</p><p>任务在后台按账号校验并发执行。</p><button class="button primary" id="confirm-verify-all">开始刷新额度</button>','REFRESH ACCOUNT INFO');
 $('#confirm-verify-all').onclick=async event=>{event.target.disabled=true;try{await startVerification(currentAccountFilter());}catch(error){toast(error.message);if(event.target.isConnected)event.target.disabled=false;}};
});
$('#accounts-refresh-at-all').addEventListener('click',()=>{
 if(state.demo||!state.connected){toast('请先连接真实服务再刷新 AT。');return;}
 showDetail('<h2>刷新当前筛选账号 AT</h2><p>使用每个账号的 RT 向上游换取新的 AT；若上游同时返回轮换后的 RT，也会保存。没有 RT 或 RT 已失效的账号会记为失败。</p><p>该操作仅对当前分组与筛选条件下的账号发起远程续期，请按需使用。任务在后台按账号校验并发执行。</p><button class="button primary" id="confirm-refresh-at-all">开始刷新 AT</button>','REFRESH ACCESS TOKEN');
 $('#confirm-refresh-at-all').onclick=async event=>{event.target.disabled=true;try{await startTokenRefresh(currentAccountFilter());}catch(error){toast(error.message);if(event.target.isConnected)event.target.disabled=false;}};
});
document.addEventListener('click',async event=>{
 const notificationButton=event.target.closest('#notifications-button');
 if(notificationButton){const panel=$('#notifications-panel'),opening=panel.classList.contains('hidden');panel.classList.toggle('hidden',!opening);notificationButton.setAttribute('aria-expanded',String(opening));return;}
 if(!event.target.closest('#notification-area')){$('#notifications-panel').classList.add('hidden');$('#notifications-button').setAttribute('aria-expanded','false');}
 if(event.target.closest('#notifications-read-all')){markAllNotificationsRead();return;}
 const notificationJob=event.target.closest('[data-notification-job]');
 if(notificationJob){const id=notificationJob.dataset.notificationJob;markNotificationRead(id);$('#notifications-panel').classList.add('hidden');$('#notifications-button').setAttribute('aria-expanded','false');notificationJob.disabled=true;try{showJob(await api('/admin/jobs/'+encodeURIComponent(id)));}catch(error){toast(error.message);}return;}
 const loginControl=event.target.closest('[data-login-job-action]');
 if(loginControl){if(state.demo||!state.connected)return;const {loginJobId:id,loginJobAction:action}=loginControl.dataset;if(action==='stop')confirmStopLoginJob(id);else await submitLoginJobAction(id,action,loginControl);return;}
 const jobButton=event.target.closest('[data-job]');
 if(jobButton){jobButton.disabled=true;try{showJob(await api('/admin/jobs/'+encodeURIComponent(jobButton.dataset.job)));}catch(error){toast(error.message);}finally{jobButton.disabled=false;}return;}
 const button=event.target.closest('[data-manage]');if(!button)return;
 if(state.demo||!state.connected){toast('演示模式无法修改账号，请先连接真实服务。');return;}
 const id=button.dataset.id, action=button.dataset.manage;
 if(action==='edit-routing'){
  const account=state.lists.accounts.items.find(item=>item.id===id);
  editAccountRouting(account);
  return;
 }
 if(action==='delete'){
  showDetail(`<h2>删除账号</h2><p>账号将从数据库和选号池中移除。已接纳的请求可以继续退场，之后的新请求不会再选中它。此操作无法撤销。</p><p class="mono">${escapeHTML(id)}</p><button class="button danger-button" data-manage="confirm-delete" data-id="${escapeHTML(id)}">确认删除这个账号</button>`,'DELETE ACCOUNT');return;
 }
 button.disabled=true;
 try{
  if(action==='verify'){await startVerification([id]);return;}
  if(action==='refresh_at'){await startTokenRefresh([id]);return;}
  if(action==='toggle')await api('/admin/accounts/'+encodeURIComponent(id),{method:'PATCH',body:JSON.stringify({enabled:button.dataset.enabled==='true'})});
  if(action==='confirm-delete')await api('/admin/accounts/'+encodeURIComponent(id),{method:'DELETE'});
  $('#detail-dialog').close();await loadList('accounts',true);refreshMetrics();toast(action==='confirm-delete'?'账号已删除。':'账号状态已更新。');
 }catch(error){toast(error.message);}finally{button.disabled=false;}
});


function resultsParams(){const period=$('#results-period').value;return period==='custom'?new URLSearchParams({from:$('#results-from').value,to:$('#results-to').value}):new URLSearchParams({period});}
async function refreshResults(force=false){
 if(!state.demo&&!state.connected)return;const params=resultsParams(),key=params.toString();if($('#results-period').value==='custom'&&(!$('#results-from').value||!$('#results-to').value))return;
 if(resultsBusy&&!force)return;if(!force&&key===resultsKey&&Date.now()-resultsAt<30000)return;
 const version=++resultsVersion;resultsBusy=true;resultsKey=key;
 try{
  const data=state.demo?{succeeded:1248,failed:8,safety_rejected:19,success_rate:99.36,successful_images:1342,p50_ms:28500,p95_ms:67300,queue_p95_ms:1200,sample_count:1248,computed_at:new Date().toISOString(),historical_image_count_unknown:0}:await api('/admin/results?'+params);
  if(version!==resultsVersion)return;resultsAt=Date.now();$('#results-error').classList.add('hidden');
  setText('stat-success',count(data.succeeded));setText('stat-failed',count(data.failed));setText('stat-safety','审核拒绝 '+count(data.safety_rejected));$('#stat-rate').innerHTML=(data.sample_count+data.failed?Number(data.success_rate).toFixed(2):'—')+'<small>%</small>';
  setText('result-images',count(data.successful_images));setText('result-p50',data.sample_count?duration(data.p50_ms):'—');setText('result-p95',data.sample_count?duration(data.p95_ms):'—');setText('result-queue',duration(data.queue_p95_ms));
  setText('results-note','成功请求耗时包含排队，不含 HTTP 响应传输；按完成日期统计。审核拒绝不计入失败和成功率。统计最多缓存 30 秒 · 更新 '+date(data.computed_at)+(data.historical_image_count_unknown?' · '+count(data.historical_image_count_unknown)+' 条旧日志未记录图片数量':''));
 }catch(e){if(version!==resultsVersion)return;setText('results-error',e.message+'；当前显示上次统计结果。');$('#results-error').classList.remove('hidden');}finally{if(version===resultsVersion)resultsBusy=false;}
}
function renderExtraMetrics(m){
 const s=m.system||{},u=m.upstream||{};
 setText('runtime-cpu',s.cpu_percent==null?'—':Number(s.cpu_percent).toFixed(1)+'%');setText('runtime-memory',bytes(s.memory_used_bytes)+(s.memory_limit_bytes?' / '+bytes(s.memory_limit_bytes):''));setText('runtime-disk',bytes(s.disk_available_bytes));setText('sse-active','活跃生成流 '+count(u.sse_active));
 const stages=Object.entries(u.stages||{}).sort((a,b)=>Number(b[1].mean_ms)-Number(a[1].mean_ms));const panel=$('.stage-panel');panel.classList.toggle('is-empty',stages.length===0);$('#stage-body').innerHTML=stages.map(([key,v])=>'<tr><td>'+escapeHTML(stageName(key))+'</td><td>'+count(v.count)+'</td><td>'+duration(v.mean_ms)+'</td><td>'+duration(v.max_ms)+'</td></tr>').join('')||'<tr><td colspan="4" class="empty-cell">有生成任务后显示阶段采样</td></tr>';
}
function stageName(key){return ({webdav_upload:'WebDAV 上传',webdav_wait:'WebDAV 排队',pow_solve:'PoW 计算',sse:'上游生成流',download:'图片下载',account_verify:'账号校验',download_wait:'下载排队',validation_wait:'解码排队'})[key]||key;}
function inputDownloadDetails(row){
 const items=row.input_downloads||[];if(!items.length)return '';
 const phases={queue:'等待下载名额',headers:'建联与等待响应头',read:'读取与校验图片',complete:'完成'};
 return '<details class="body-section"><summary>参考图下载诊断（'+items.length+' 次）</summary><p class="small muted">单张超时包含排队、重定向、建联和读取；请求响应头耗时包含代理连接与上游等待。仅记录主机名。</p>'+items.map((d,i)=>'<article class="attempt"><h3>'+escapeHTML((i+1)+'. '+d.host)+'</h3><p>'+escapeHTML(date(d.started_at))+' · '+escapeHTML(phases[d.phase]||d.phase)+(d.error_code?' · '+escapeHTML(d.error_code):'')+'</p><div class="stages-grid">'+[['总耗时',duration(d.duration_ms)],['下载排队',duration(d.queue_ms)],['建联与响应头',duration(d.headers_ms)],['读取与校验',duration(d.read_ms)],['读取字节数',count(d.bytes)],['HTTP 状态',d.http_status||'未收到'],['重定向次数',d.redirects||0]].map(([k,v])=>'<div><span>'+escapeHTML(k)+'</span><span>'+escapeHTML(String(v))+'</span></div>').join('')+'</div></article>').join('')+'</details>';
}
function attemptGroupLabel(attempt){return attempt.group_name||(attempt.group_id==='ungrouped'?'未分组':attempt.group_id||'历史未记录');}
function bodySections(row){return '<h3>实际调用报文</h3><p class="small muted">保留调用方原始字段；长字符串点击后加载。异步创建响应与任务查询响应分别展示。升级前的日志可能没有原始报文。</p>'+[['request','请求体'],['response',row.is_async?'创建响应体':'响应体'],...(row.is_async?[['task_response','任务查询响应体（最近一次终态）']]:[])].map(([kind,label])=>'<details class="body-section" data-body-kind="'+kind+'"><summary>'+label+'</summary><div class="body-status">展开后读取</div><div class="json-tree hidden"></div><button type="button" class="raw-body-button">查看完整原文（按需加载）</button><pre class="raw-body hidden"></pre></details>').join('');}
function appendImageDiagnostics(host,diagnostics,isFile=false){
 if(!diagnostics)return;
 const labels={prepare:'会话准备',has_conduit_token:'已取得准备令牌',error_code:'错误码',stream:'上游生成流',poll:'结果补查',started_at:'开始时间',duration_ms:'耗时（毫秒）',http_status:'上游 HTTP 状态码',end_reason:'结束方式',bytes:'读取字节数',events:'事件数量',invalid_events:'无法解析的事件数',has_conversation:'已获取会话标识',image_refs:'生成图片标识数',tool_invoked:'已调用工具',server_tool_invoked:'上游结束元数据中的工具调用标记',turn_use_case:'上游任务用途',output_state:'生成流输出情况',policy_rejected:'安全审核拒绝',first_events:'开头事件摘要',last_events:'末尾事件摘要',offset_ms:'距流开始（毫秒）',type:'事件类型',operation:'补丁操作',path:'补丁路径',role:'消息角色',content_type:'内容类型',message_status:'消息状态',finish_reason:'结束原因',configured_timeout_ms:'补查配置预算（毫秒）',outcome:'补查结果',image_source:'图片命中来源',sources:'各补查接口',source:'接口',requests:'发起查询次数',responses:'收到 HTTP 响应次数',successful_responses:'成功读取次数',errors:'查询失败次数',canceled_requests:'收尾取消次数',http_statuses:'实际 HTTP 状态码分布',last_http_status:'最近实际 HTTP 状态码',last_error_code:'最近错误码',last_duration_ms:'最近查询耗时（毫秒）',last_response_bytes:'最近响应字节数',last_response:'最近响应摘要',result_type:'响应类型',matching_tasks:'匹配当前会话的任务数',messages:'消息数',roles:'消息角色',content_types:'内容类型',message_statuses:'消息状态',phase:'失败所在阶段',stream_started_at:'生成流请求开始时间',headers_at:'收到响应头时间',first_byte_at:'首包时间',last_byte_at:'最后收包时间',last_event_at:'最后有效事件时间',last_message_at:'最后消息变更时间',stream_bytes:'生成流接收字节数',stream_idle_ms:'流结束前无数据时长（毫秒）',message_idle_ms:'流结束前无消息变更时长（毫秒）',stream_complete:'已收到会话结束事件',stream_poll_requests:'流期间补查次数',poll_errors:'补查失败次数',last_poll_at:'最后补查时间',last_poll_error:'最近补查错误',stream_http_status:'生成流 HTTP 状态码',stream_events:'生成流事件数量',stream_done:'已收到流结束标记',stream_finished:'已收到完整最终回复',stream_end_reason:'生成流结束原因',poll_requests:'文件补查次数',primary_found:'已找到主文件标识',archive_found:'已找到素材 ZIP 标识',last_messages:'最近工具与最终回复摘要',status:'消息状态',text:'上游文字摘要',truncated:'正文已缩略'};
 const values={token_ready:'准备令牌就绪',token_optional:'准备成功但令牌为空，兼容继续提交',invalid_response:'准备响应无效',request_failed:'准备请求失败',upstream_error:'上游明确错误',delta_encoding:'流编码声明',no_generation_observed:'未观察到生成输出',tool_without_image:'已调用工具但没有图片标识',text_only:'仅返回文字',policy_rejected:'安全审核拒绝',image_target_missing:'未取得所需参考图',upstream_stream_error:'生成流明确报错',upstream_image_error:'上游图片生成服务故障',done:'收到 [DONE]',message_stream_complete:'已收到会话结束事件',files_ready:'补查已找到完整文件，结束流等待',conversation_finished:'补查发现最终回复已结束',conversation_error:'补查发现明确上游错误',file_output_missing:'上游已结束但未提供完整文件',eof:'流关闭，未收到 [DONE]',hard_timeout:'上游流阶段硬超时',parent_timeout:'请求预算或调用方时限耗尽',request_cancelled:'调用方取消',image_found:'取得图片标识',timeout:'补查窗口耗尽',upstream_rate_limited:'上游限流',conversation:'会话接口',tasks:'任务接口',conversation_response:'会话响应',matching_task_response:'匹配当前会话的任务响应',no_matching_task:'未找到当前会话的任务',http_error:'上游 HTTP 错误',transport_error:'连接或读取失败',invalid_json:'无法解析 JSON',input_too_large:'提交给上游的消息过长',file_timeout:'文件任务总预算耗尽','context deadline exceeded':'总预算耗尽','context canceled':'任务取消'};
 const translated=value=>{
  if(Array.isArray(value))return value.map(translated);
  if(value&&typeof value==='object')return Object.fromEntries(Object.entries(value).map(([key,item])=>[Object.hasOwn(labels,key)?labels[key]:key,translated(item)]));
  return typeof value==='string'&&Object.hasOwn(values,value)?values[value]:value;
 };
 const details=document.createElement('details');details.className='upstream-raw-details';
 const summary=document.createElement('summary');summary.textContent=isFile?'文件生成诊断':'生成流与补查诊断（脱敏摘要）';details.append(summary);
 const note=document.createElement('p');note.className='small muted';note.textContent=isFile?'按本次账号尝试记录失败阶段、流结束方式、文件发现情况，以及最近 5 条工具/最终回复摘要，每条最多 2 KiB；不保存用户消息、隐藏推理或授权信息。':'按本次账号尝试独立记录。首尾事件仅保留结构信息，不包含提示词、图片内容、图片地址或令牌。收尾取消不计为上游查询失败。';details.append(note);
 const pre=document.createElement('pre');pre.textContent=JSON.stringify(translated(diagnostics),null,2);details.append(pre);host.append(details);
}
async function showAttemptResponse(index){
 const row=activeRequestDetail,attempt=row?.attempts?.[index];if(!row||!attempt)return;
 const host=$('#caller-response-content');host.replaceChildren();
 $('#raw-response-title').textContent='第 '+(index+1)+' 次尝试 · '+(attempt.code||'成功');
 $('#raw-response-note').textContent='当前尝试的结果与整条请求的最终响应分开展示。切号前的失败不会单独返回给调用方。';
 const attemptSection=document.createElement('section');attemptSection.className='caller-response-section';
 const attemptHeading=document.createElement('h3');attemptHeading.textContent='当前账号尝试结果（内部）';attemptSection.append(attemptHeading);
 const attemptMeta=document.createElement('p');attemptMeta.className='small muted';attemptMeta.textContent=(attempt.email||attempt.account_id||'未知账号')+' · 调用时分组：'+attemptGroupLabel(attempt)+' · 耗时 '+duration(attempt.duration_ms);attemptSection.append(attemptMeta);
 const attemptBody=document.createElement('pre');attemptBody.textContent=JSON.stringify({attempt:index+1,status:attempt.code?'failed':'succeeded',http_status:attempt.http_status||null,...(attempt.code?{error:attempt.error||{code:attempt.code,message:'旧日志未保存本次尝试的具体错误说明，请查看下方上游原始响应。'}}:{})},null,2);attemptSection.append(attemptBody);
 host.append(attemptSection);
 if(!attempt.http_status){const legacy=document.createElement('p');legacy.className='small muted';legacy.textContent='该次尝试未单独记录 HTTP 状态码，不使用整条请求的状态码代替。';attemptSection.append(legacy);}
 appendImageDiagnostics(host,attempt.diagnostics);
 appendImageDiagnostics(host,attempt.file_diagnostics,true);
 if(attempt.raw_response){
  const details=document.createElement('details');details.className='upstream-raw-details';
  const summary=document.createElement('summary');summary.textContent='当前尝试的上游原始响应（诊断信息）';details.append(summary);
  const pre=document.createElement('pre');pre.textContent=attempt.raw_response;details.append(pre);
  if(attempt.raw_response_truncated){const note=document.createElement('p');note.className='small muted';note.textContent='原始响应超过保存上限，已截断。新版生成流保留开头与末尾，中间省略处有标记；旧日志可能仅保留开头。';details.append(note);}
  host.append(details);
 }
 const responses=row.is_async?[['response','创建响应体'],['task_response','任务查询响应体（最近一次终态）']]:[['response','响应体']];
 for(const [kind,title] of responses){
  const section=document.createElement('section');section.className='caller-response-section';section.dataset.kind=kind;
  const heading=document.createElement('h3');heading.textContent='整条请求 · '+title;section.append(heading);
  const meta=document.createElement('p');meta.className='caller-response-meta small muted';meta.textContent='正在读取响应…';section.append(meta);
  const tree=document.createElement('div');tree.className='json-tree hidden';section.append(tree);
  host.append(section);
 }
 $('#raw-response-dialog').showModal();
 await Promise.all($$('.caller-response-section[data-kind]',host).map(async section=>{
  const kind=section.dataset.kind,meta=$('.caller-response-meta',section),tree=$('.json-tree',section);
  if(state.demo){meta.textContent='界面演示不保存真实响应体。';return;}
  try{
   const data=await api('/admin/requests/'+encodeURIComponent(row.id)+'/body/'+kind,{timeout:30000});
   meta.textContent='HTTP '+data.http_status+' · 返回时间 '+date(data.captured_at)+' · '+count(data.bytes)+' 字节';
   if(data.tree)renderJSONNode(data.tree,'',tree);
   else if(data.raw_only){const pre=document.createElement('pre');pre.textContent=data.preview;tree.append(pre);}
   else tree.textContent=data.multipart?'multipart 响应不支持结构化预览。':'没有可展示的 JSON 响应体。';
   tree.classList.remove('hidden');
  }catch(error){meta.textContent=error.message+'（可能是旧日志未记录该响应）';}
 }));
}
$('#caller-response-content').addEventListener('click',async event=>{
 const button=event.target.closest('.deferred-value');if(!button)return;
 const section=button.closest('.caller-response-section'),kind=section?.dataset.kind,n=button._deferred;if(!section||!n)return;
 button.disabled=true;button.textContent='正在加载…';
 try{const value=await api('/admin/requests/'+encodeURIComponent(activeRequestDetail.id)+'/body/'+kind+'?offset='+n.offset+'&length='+n.length,{timeout:60000});if(!button.isConnected)return;$('.json-value',button.parentElement).textContent=JSON.stringify(value);button.remove();}
 catch(error){button.disabled=false;button.textContent='重试加载';toast(error.message);}
});
function renderJSONNode(n,path,host){
 if(n.kind==='object'||n.kind==='array'){
  const container=document.createElement('details');container.open=true;const summary=document.createElement('summary');summary.textContent=(path?JSON.stringify(path)+': ':'')+(n.kind==='object'?'{':'[')+' '+(n.children||[]).length+' 项';container.append(summary);for(const child of n.children||[])renderJSONNode(child.node,child.key,container);host.append(container);return;
 }
 const line=document.createElement('div');line.className='json-leaf';const key=document.createElement('span');key.className='json-key';key.textContent=path!==''?JSON.stringify(path)+': ':'';line.append(key);const value=document.createElement('span');value.className='json-value';line.append(value);
 if(n.deferred){value.textContent=n.value;const button=document.createElement('button');button.type='button';button.className='deferred-value';button.textContent='加载完整值';button._deferred=n;line.append(button);}else value.textContent=JSON.stringify(n.value);host.append(line);
}
function installBodySections(id){
 for(const section of $$('.body-section')){
  const kind=section.dataset.bodyKind,endpoint='/admin/requests/'+encodeURIComponent(id)+'/body/'+kind;let loaded=false,busy=false;
  section.addEventListener('toggle',async()=>{
   if(!section.open||loaded||busy)return;busy=true;const status=$('.body-status',section),tree=$('.json-tree',section);status.textContent='正在读取报文结构…';
   try{if(state.demo){status.textContent='界面演示不保存真实报文。';loaded=true;return;}const data=await api(endpoint,{timeout:30000});if(!section.isConnected)return;tree.replaceChildren();if(data.multipart){section.dataset.multipart='1';$('.raw-body-button',section).textContent='下载完整 multipart 原文';tree.textContent='multipart 请求包含二进制参考图片，完整原文按需下载。';}else if(data.raw_only){const pre=document.createElement('pre');pre.textContent=data.preview;tree.append(pre);const note=document.createElement('p');note.textContent=(data.content_type==='text/event-stream'?'SSE 流式响应':'非完整 JSON 报文')+'，仅预览前 4 KiB；完整原文可按需加载。';tree.append(note);}else{renderJSONNode(data.tree,'',tree);}tree.classList.remove('hidden');status.textContent=count(data.bytes)+' 字节 · HTTP '+data.http_status+' · 返回时间 '+date(data.captured_at);loaded=true;}catch(e){status.textContent=e.message+'；收起后可再次展开重试。';}finally{busy=false;}
  });
  section.addEventListener('click',async event=>{const rawButton=event.target.closest('.raw-body-button');if(rawButton){if(state.demo){toast('界面演示不保存真实报文。');return;}rawButton.disabled=true;rawButton.textContent='正在加载原文…';try{const response=await adminFetch(endpoint+'?raw=1',{timeout:60000});if(!response.ok)throw new Error('原文读取失败（'+response.status+'）');if(section.dataset.multipart==='1'){const blob=await response.blob();const url=URL.createObjectURL(blob),link=document.createElement('a');link.href=url;link.download='request.multipart';link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);rawButton.disabled=false;rawButton.textContent='下载完整 multipart 原文';return;}const text=await response.text();if(!rawButton.isConnected)return;const pre=$('.raw-body',section);pre.textContent=text;pre.classList.remove('hidden');rawButton.remove();}catch(e){rawButton.disabled=false;rawButton.textContent='重试读取原文';toast(e.message);}return;}const button=event.target.closest('.deferred-value');if(!button)return;button.disabled=true;button.textContent='正在加载…';const n=button._deferred;
   try{const value=await api(endpoint+'?offset='+n.offset+'&length='+n.length,{timeout:60000});if(!button.isConnected)return;$('.json-value',button.parentElement).textContent=JSON.stringify(value);button.remove();}catch(e){button.disabled=false;button.textContent='重试加载';toast(e.message);}
  });
 }
}
$('#results-period').addEventListener('change',()=>{$('#results-dates').classList.toggle('hidden',$('#results-period').value!=='custom');refreshResults(true);});
for(const id of ['results-from','results-to'])$('#'+id).addEventListener('change',()=>refreshResults(true));
for(const id of ['logs-kind','logs-key','logs-async','logs-format','logs-from','logs-to'])$('#'+id).addEventListener('change',()=>{if(Boolean($('#logs-from').value)!==Boolean($('#logs-to').value))return;loadList('logs',true);});
$('#refresh-button').addEventListener('click',()=>refreshResults(true));

function storageCard(label,value,note=''){return '<div class="storage-stat"><span>'+escapeHTML(label)+'</span><strong>'+escapeHTML(value)+'</strong><small>'+escapeHTML(note)+'</small></div>';}
async function loadStorage(force=false){
 clearTimeout(storageState.timer);if(!['images','logs'].includes(state.page)||document.hidden)return;
 if(state.demo){for(const kind of ['images','logs']){$('#'+kind+'-storage-summary').innerHTML=storageCard('记录数量','0','界面演示，无真实存储')+storageCard('占用空间','0 MiB')+storageCard('待删文件','0');$('#'+kind+'-retention-status').textContent='界面演示不执行清理。';}return;}
 if(!state.connected||storageState.busy)return;storageState.busy=true;const version=storageState.version;
 try{const data=await api('/admin/storage');if(version!==storageState.version)return;const s=data.summary;
 $('#images-storage-summary').innerHTML=storageCard('图片数量',count(s.images.count),data.indexing?'正在建立历史图片索引':data.index_error||'数据库索引统计')+storageCard('原图占用',bytes(s.images.bytes),'不含缩略图缓存')+storageCard('待删文件',count(s.pending_files),bytes(s.pending_bytes)+' · 包含日志文件');
 $('#logs-storage-summary').innerHTML=storageCard('调用日志',count(s.logs.count),'统计每 30 秒更新')+storageCard('响应文件占用',bytes(s.logs.response_bytes),'原始请求体 '+bytes(s.logs.request_bytes))+storageCard('数据库已分配',bytes(s.logs.database_bytes),'含日志、报文表与异步任务；清理后空间供数据库复用');
 for(const policy of data.policies){const kind=policy.resource,form=$('#'+kind+'-retention-form');storageState.policies[kind]=policy;if(force||!form.dataset.dirty){$('#'+kind+'-retain-hours').value=policy.retain_hours;$('#'+kind+'-auto-clean').checked=policy.enabled;$('#'+kind+'-clean-interval').value=policy.interval_minutes;}
 $('#'+kind+'-retention-status').textContent=(policy.enabled?'自动清理已开启 · 下次执行 '+date(policy.next_run_at):'自动清理已关闭')+' · 配置保存在数据库，重启沿用计时。'+(kind==='images'&&data.indexing?' 正在建立历史图片索引。':'');
 $('#'+kind+'-clean-now').disabled=Boolean(data.busy[kind]||(kind==='images'&&data.indexing));
 const job=data.jobs.find(j=>j.kind==='cleanup_'+kind);const previous=storageState.jobs[kind];storageState.jobs[kind]=job;if(job&&job.status!=='running'&&previous?.status==='running'&&job.id===previous.id){if(kind==='images'&&state.page==='images')loadImages(true);if(kind==='logs'&&state.page==='logs')loadList('logs',true);}$('#'+kind+'-cleanup-job').textContent=job?('最近清理 · '+({running:'执行中',succeeded:'已完成',failed:'未完整完成'}[job.status]||job.status)+' · 已扫描 '+count(job.processed)+' · 已清理 '+count(job.succeeded)+' · 跳过 '+count(job.duplicates)+' · 失败 '+count(job.failed)+'。'+(job.message||'')+(job.errors?.length?'；'+job.errors.map(e=>e.message).join('；'):'')):'';
 }
 }catch(e){if(version===storageState.version)$('#'+state.page+'-retention-status').textContent=e.message;}
 finally{storageState.busy=false;if(version===storageState.version&&['images','logs'].includes(state.page))storageState.timer=setTimeout(()=>loadStorage(),5000);}
}
async function loadImages(reset=false){
 if(reset){imageState.cursors=[''];imageState.page=0;imageState.next='';}const version=++imageState.version;const gallery=$('#images-gallery');
 if(!state.connected||state.demo){gallery.innerHTML='<div class="gallery-empty">'+(state.demo?'界面演示不保存真实图片。':'连接服务后查看生成的图片。')+'</div>';updateImagePagination();return;}
 gallery.innerHTML='<div class="gallery-empty">正在读取图片索引…</div>';
 try{const from=$('#images-from').value,to=$('#images-to').value;if(Boolean(from)!==Boolean(to))throw new Error('请选择完整的开始与结束日期。');const q=new URLSearchParams({limit:'24',q:$('#images-search').value.trim(),cursor:imageState.cursors[imageState.page]||'',from,to});const data=await api('/admin/images?'+q);if(version!==imageState.version)return;imageState.next=data.next_cursor||'';
 gallery.innerHTML=data.items.length?data.items.map(im=>{const source='/images/'+encodeURIComponent(im.name),thumb='/images/thumbnails/'+encodeURIComponent(im.name);return '<article class="image-card"><a href="'+source+'" target="_blank" rel="noopener" aria-label="查看原图 '+escapeHTML(im.name)+'"><img loading="lazy" decoding="async" src="'+thumb+'" alt="生成图片预览"></a><div class="image-caption"><strong title="'+escapeHTML(im.name)+'">'+escapeHTML(im.name)+'</strong><small>'+date(im.created_at)+' · '+bytes(im.bytes)+'</small>'+(im.request_id?'<button class="text-button" data-image-request="'+escapeHTML(im.request_id)+'">查看调用日志</button>':'<small>历史图片</small>')+'</div></article>';}).join(''):'<div class="gallery-empty">没有符合筛选条件的图片。</div>';
 }catch(e){if(version===imageState.version)gallery.innerHTML='<div class="gallery-empty">'+escapeHTML(e.message)+'</div>';}
 finally{if(version===imageState.version)updateImagePagination();}
}
function updateImagePagination(){$('#images-page').textContent='第 '+(imageState.page+1)+' 页';$('#images-prev').disabled=imageState.page===0;$('#images-next').disabled=!imageState.next;}
for(const kind of ['images','logs']){
 const form=$('#'+kind+'-retention-form');form.addEventListener('input',()=>{form.dataset.dirty='true';});
 form.addEventListener('submit',async event=>{event.preventDefault();if(state.demo){toast('演示模式不会保存清理策略。');return;}if(!state.connected){showConnection();return;}const policy=storageState.policies[kind];if(!policy){toast('请等待清理策略加载完成。');return;}const button=$('button[type=submit]',form);button.disabled=true;try{await api('/admin/storage/'+kind,{method:'PUT',body:JSON.stringify({enabled:$('#'+kind+'-auto-clean').checked,retain_hours:Number($('#'+kind+'-retain-hours').value),interval_minutes:Number($('#'+kind+'-clean-interval').value),revision:policy.revision})});delete form.dataset.dirty;toast('清理策略已保存。');await loadStorage(true);}catch(e){toast(e.message);}finally{button.disabled=false;}});
 $('#'+kind+'-clean-now').addEventListener('click',async()=>{if(state.demo){toast('演示模式不会删除数据。');return;}if(!state.connected){showConnection();return;}const hours=Number($('#'+kind+'-retain-hours').value);if(!Number.isInteger(hours)||hours<1||hours>87600){toast('保留时间为 1～87600 小时。');return;}const cutoff=new Date(Date.now()-hours*3600000);if(!confirm('确认清理 '+date(cutoff)+' 以前的'+(kind==='images'?'图片？原有图片链接将失效。':'日志及已完成异步任务记录？')+' 此操作无法撤销。'))return;const button=$('#'+kind+'-clean-now');button.disabled=true;try{await api('/admin/storage/'+kind+'/cleanup',{method:'POST',body:JSON.stringify({retain_hours:hours})});toast('清理任务已在后台启动。');await loadStorage();if(kind==='images')loadImages(true);else loadList('logs',true);}catch(e){toast(e.message);button.disabled=false;}});
}
$('#images-refresh').addEventListener('click',()=>{loadImages(true);loadStorage();});
$('#images-prev').addEventListener('click',()=>{if(imageState.page>0){imageState.page--;loadImages();}});
$('#images-next').addEventListener('click',()=>{if(imageState.next){imageState.page++;imageState.cursors[imageState.page]=imageState.next;loadImages();}});
let imageSearchTimer;$('#images-search').addEventListener('input',()=>{clearTimeout(imageSearchTimer);imageSearchTimer=setTimeout(()=>loadImages(true),350);});
for(const id of ['images-from','images-to'])$('#'+id).addEventListener('change',()=>{if(Boolean($('#images-from').value)===Boolean($('#images-to').value))loadImages(true);});
$('#images-gallery').addEventListener('click',event=>{const button=event.target.closest('[data-image-request]');if(button)requestDetail(button.dataset.imageRequest);});


function expireSession(message='已退出登录。'){
 accountTests.reset();
 accountOAuthDraft=null;
 historyData=null;historyVersion++;webdavVersion++;webdavDirty=false;accessVersion++;state.sessionVersion++;state.connected=false;state.demo=false;state.metrics=null;state.samples=[];state.settings=[];state.limits=[];state.draft={};state.saved='';
 document.body.classList.add('auth-required');
 clearInterval(state.timer);clearTimeout(state.jobsTimer);clearTimeout(storageState.timer);resetLists();resultsVersion++;resultsAt=0;resultsKey='';
 $('#detail-dialog').close();$('#detail-content').replaceChildren();$('#access-panel').replaceChildren();$('#webdav-panel').replaceChildren();$('#proxy-panel').replaceChildren();proxyVersion++;$('#models-panel').replaceChildren();modelVersion++;clearTimeout(modelTimer);$('#images-gallery').replaceChildren();$('#settings-fields').replaceChildren();state.jobs=[];renderNotifications();$('#notifications-panel').classList.add('hidden');$('#notifications-button').setAttribute('aria-expanded','false');
 for(const kind of ['accounts','logs'])renderEmpty(kind,'登录后查看记录。');updateConnectionUI();showConnection();$('#connect-error').textContent=message;
}
async function connectSession(){
 const [config,metrics]=await Promise.all([api('/admin/config'),api('/admin/metrics')]);
  state.sessionVersion++;state.connected=true;state.demo=false;document.body.classList.remove('auth-required');if($('#connect-dialog').open)$('#connect-dialog').close();state.metrics=metrics;state.samples=[];resultsAt=0;resultsKey='';installSettings(config);resetLists();updateConnectionUI();renderMetrics(metrics);await refreshMetrics();navigate(state.page);refreshJobs();resetTimer();
}
async function restoreSession(){
 try{await api('/admin/session');await connectSession();}
 catch(error){document.body.classList.remove('auth-pending');document.body.classList.add('auth-required');showConnection();if(error.code!==401)$('#connect-error').textContent='暂时无法恢复登录：'+error.message;}
}
async function logoutAdmin(){
 try{await api('/admin/session',{method:'DELETE'});expireSession('已主动退出登录。');}
 catch(error){if(state.connected)toast('退出未完成：'+error.message);}
}
let accessVersion=0;
async function renderAccess(){
 const panel=$('#access-panel'),version=++accessVersion;
 if(state.demo||!state.connected){panel.innerHTML='<div class="empty-cell">登录真实服务后管理密钥。</div>';return;}
 panel.innerHTML='<div class="empty-cell">正在读取访问配置…</div>';
 try{
 const data=await api('/admin/api-keys');if(version!==accessVersion||!state.connected||state.group!=='access')return;
 panel.innerHTML=`<div class="panel access-section"><div class="panel-heading"><div><h2>管理员登录</h2><p>当前会话会保持登录。另一个浏览器登录、主动退出或更换密钥时，会更新登录状态。</p></div><button class="button" id="access-logout">退出登录</button></div><form id="admin-key-form" class="access-form"><label class="form-label" for="current-admin-key">当前管理员密钥</label><input id="current-admin-key" class="key-input" type="password" autocomplete="current-password" required><label class="form-label" for="new-admin-key">新管理员密钥</label><input id="new-admin-key" class="key-input" type="password" autocomplete="new-password" minlength="16" maxlength="256" required><label class="form-label" for="confirm-admin-key">确认新密钥</label><input id="confirm-admin-key" class="key-input" type="password" autocomplete="new-password" minlength="16" maxlength="256" required><p class="small muted">16～256 字节。保存后立即生效并保持当前浏览器登录；其他会话及旧管理员密钥失效。配置保存在数据库，重启不会被 .env 覆盖。</p><div class="form-error" id="admin-key-error" role="alert"></div><button class="button primary" type="submit">修改管理员密钥</button></form></div><div class="panel access-section"><div class="panel-heading"><div><h2>图片调用密钥</h2><p>用于生成图片、查询任务和获取模型列表。停用或删除立即影响后续请求，已接纳的任务继续执行。</p></div><button class="button primary" id="api-key-add">新增密钥</button></div><div id="api-key-list">${data.items.map((item,index)=>`<div class="access-key-row"><div class="access-key-info"><strong>${escapeHTML(item.name)}</strong><span class="badge ${item.enabled?'success':'neutral'}">${item.enabled?'已启用':'已停用'}</span><div class="mono access-key-preview">…${escapeHTML(item.key.slice(-8))}</div><p class="small muted">并发 ${count(item.active)} / ${item.concurrency?count(item.concurrency):'不限'} · 线路 ${escapeHTML(item.routes?.length===1?(item.routes[0]==='codex'?'Codex':'Web'):'全部')} · 分组 ${escapeHTML(item.group_id||'全部')} · 创建于 ${escapeHTML(date(item.created_at))}</p></div><div class="access-key-actions"><button class="button" data-key-stats="${index}">调用统计</button><button class="button" data-edit-key="${index}">查看 / 编辑</button><button class="button" data-toggle-key="${index}">${item.enabled?'停用':'启用'}</button><button class="text-button" data-delete-key="${index}">删除</button></div></div>`).join('')||'<div class="empty-cell">还没有调用密钥，请新增后使用图片接口。</div>'}</div><p class="small muted access-key-note">调用密钥独立于管理员和账号推送密钥。各调用密钥共享号池；新任务只能用创建它的 Key 查询。并发上限包含排队与执行中的任务，0 表示不额外限制，全局容量仍然生效。</p></div>`;
 $('#access-logout').onclick=logoutAdmin;
 $('#admin-key-form').onsubmit=async event=>{
 event.preventDefault();const button=$('button[type="submit"]',event.target),error=$('#admin-key-error');error.textContent='';
 if($('#new-admin-key').value!==$('#confirm-admin-key').value){error.textContent='两次输入的新密钥不一致。';return;}button.disabled=true;
 try{await api('/admin/access/admin-key',{method:'PUT',body:JSON.stringify({current_key:$('#current-admin-key').value,new_key:$('#new-admin-key').value})});event.target.reset();toast('管理员密钥已更新，当前浏览器保持登录。');}
 catch(e){if(error.isConnected)error.textContent=e.message;}finally{button.disabled=false;}
 };
 $('#api-key-add').onclick=()=>editAPIKey();
 $$('[data-key-stats]',panel).forEach(button=>button.onclick=()=>showKeyStats(data.items[Number(button.dataset.keyStats)]));
 $$('[data-edit-key]',panel).forEach(button=>button.onclick=()=>editAPIKey(data.items[Number(button.dataset.editKey)]));
 $$('[data-toggle-key]',panel).forEach(button=>button.onclick=async()=>{const item=data.items[Number(button.dataset.toggleKey)];button.disabled=true;try{await api('/admin/api-keys/'+encodeURIComponent(item.id),{method:'PUT',body:JSON.stringify({name:item.name,key:'',enabled:!item.enabled,routes:item.routes||[],group_id:item.group_id||'',revision:item.revision})});await renderAccess();}catch(e){toast(e.message);button.disabled=false;}});
 $$('[data-delete-key]',panel).forEach(button=>button.onclick=async()=>{const item=data.items[Number(button.dataset.deleteKey)];if(!confirm('删除调用密钥「'+item.name+'」？使用该 Key 的后续调用将无法通过鉴权。'))return;button.disabled=true;try{await api('/admin/api-keys/'+encodeURIComponent(item.id),{method:'DELETE',body:JSON.stringify({revision:item.revision})});await renderAccess();}catch(e){toast(e.message);button.disabled=false;}});
 }catch(error){if(version===accessVersion&&state.connected)panel.innerHTML='<div class="empty-cell">'+escapeHTML(error.message)+'</div>';}
}
function editAPIKey(item){
 showDetail(`<h2>${item?'查看 / 编辑调用密钥':'新增调用密钥'}</h2><form id="api-key-form"><label class="form-label" for="api-key-name">名称</label><input id="api-key-name" class="key-input" value="${escapeHTML(item?.name||'')}" maxlength="80" required><label class="form-label" for="api-key-value">调用密钥</label><input id="api-key-value" class="key-input" type="text" autocomplete="off" spellcheck="false" value="${escapeHTML(item?.key||'')}" placeholder="留空自动生成随机密钥"><p class="small muted">新建时留空自动生成；编辑时留空保留原值。自定义密钥需要 16～256 字节。</p><label class="form-label" for="api-key-concurrency">并发上限</label><input id="api-key-concurrency" class="key-input" type="number" min="0" step="1" value="${item?.concurrency||0}" required><p class="small muted">0 表示不额外限制。包含已接纳的排队及执行任务，异步任务也占名额直到结束；超过上限返回 429。与全局执行容量共同生效，调低不会中断在途任务。</p><label class="form-label" for="api-key-routes">允许线路</label><select id="api-key-routes" class="key-input"><option value="" ${!item?.routes?.length||item.routes.length>1?'selected':''}>全部线路</option><option value="web" ${item?.routes?.length===1&&item.routes[0]==='web'?'selected':''}>Web 生图</option><option value="codex" ${item?.routes?.length===1&&item.routes[0]==='codex'?'selected':''}>Codex 生图</option></select><p class="small muted">选择“全部线路”表示 Web/Codex 都允许；选择单条线路后只会从对应线路账号中选号。</p><label class="form-label" for="api-key-group">绑定账号分组</label><select id="api-key-group" class="key-input"><option value="">全部分组</option>${accountGroupOptions(item?.group_id||'')}</select><p class="small muted">不绑定分组表示所有分组；绑定后图片请求只使用该分组账号。</p><label class="form-label"><input id="api-key-enabled" type="checkbox" ${!item||item.enabled?'checked':''}> 启用此密钥</label><div id="api-key-error" class="form-error" role="alert"></div><div class="access-key-actions"><button class="button" type="button" id="api-key-copy">复制密钥</button><button class="button primary" type="submit">保存密钥</button></div></form>`,'API KEY');
 $('#api-key-copy').onclick=async()=>{const value=$('#api-key-value').value;if(!value){toast('请先保存生成密钥。');return;}try{await navigator.clipboard.writeText(value);toast('调用密钥已复制。');}catch{ $('#api-key-value').select();toast('已选中密钥，可手动复制。');}};
 $('#api-key-form').onsubmit=async event=>{event.preventDefault();const button=$('button[type="submit"]',event.target),error=$('#api-key-error');button.disabled=true;try{const data=await api('/admin/api-keys'+(item?'/'+encodeURIComponent(item.id):''),{method:item?'PUT':'POST',body:JSON.stringify({name:$('#api-key-name').value,key:$('#api-key-value').value,enabled:$('#api-key-enabled').checked,concurrency:Number($('#api-key-concurrency').value),routes:$('#api-key-routes').value?[$('#api-key-routes').value]:[],group_id:$('#api-key-group').value,revision:item?.revision||0})});await renderAccess();editAPIKey(data.item);toast('调用密钥已保存。');}catch(e){if(error.isConnected)error.textContent=e.message;}finally{button.disabled=false;}};
}

async function loadKeyFilters(){
 if(state.demo||!state.connected)return;
 try{const data=await api('/admin/api-keys');if(!state.connected)return;const select=$('#logs-key'),value=select.value;
 select.replaceChildren(new Option('全部调用 Key',''));for(const k of data.items)select.add(new Option(k.name,k.id));
 if(value&&!data.items.some(k=>k.id===value))select.add(new Option('历史 Key · '+value,value));select.value=value;
 }catch(e){toast(e.message);}
}
async function showKeyStats(item){
 showDetail('<h2>'+escapeHTML(item.name)+' · 调用统计</h2><label class="form-label">统计日期<select id="key-stats-period" class="key-input"><option value="today">今天</option><option value="yesterday">昨天</option><option value="7d">近 7 天</option><option value="30d">近 30 天</option></select></label><div id="key-stats-data" aria-live="polite"></div>','KEY STATISTICS');
 const update=async()=>{const target=$('#key-stats-data');if(!target)return;target.textContent='正在统计…';
 try{const data=await api('/admin/api-key-stats?'+new URLSearchParams({api_key_id:item.id,period:$('#key-stats-period').value}));if(!target.isConnected)return;
 target.innerHTML='<div class="detail-meta"><span class="badge neutral">在途 '+count(data.active)+'</span><span class="badge neutral">请求 '+count(data.requests)+'</span><span class="badge success">成功 '+count(data.succeeded)+'</span><span class="badge failed">失败 '+count(data.failed)+'</span><span class="badge safety">审核拒绝 '+count(data.safety_rejected)+'</span></div><p>成功率 '+Number(data.success_rate).toFixed(2)+'% · 成功图片 '+count(data.successful_images)+'</p><p class="mono">P50 '+duration(data.p50_ms)+' · P95 '+duration(data.p95_ms)+'</p><p class="small muted">'+escapeHTML(data.duration_scope)+'。按北京时间完成日期筛选，历史未关联 Key 的记录不计入此 Key。</p>';
 }catch(e){if(target.isConnected)target.textContent=e.message;}};
 $('#key-stats-period').onchange=update;await update();
}

let webdavVersion=0,webdavDirty=false;
async function renderWebDAV(){
 const target=$('#webdav-panel'),version=++webdavVersion,session=state.sessionVersion;
 target.innerHTML='<article class="panel"><div class="panel-heading"><h2>WebDAV 图床</h2></div><p class="empty-cell">正在读取配置…</p></article>';
 try{
  const data=state.demo?{config:{enabled:false,upload_base64:false,url:'',public_url:'',root:'',username:'',concurrency:16,timeout_seconds:30,retries:1},revision:0,has_password:false}:await api('/admin/webdav');
  if(version!==webdavVersion||session!==state.sessionVersion||state.group!=='webdav')return;
  const c=data.config;webdavDirty=false;
  const text=(key,label,help,password=false)=>'<div class="setting-row setting-text-row"><div><label class="setting-label" for="dav-'+key+'">'+label+'</label><p class="setting-description">'+help+'</p></div><div class="setting-control"><input id="dav-'+key+'" name="'+key+'" type="'+(password?'password':'text')+'" value="'+escapeHTML(c[key]||'')+'" '+(password?'autocomplete="new-password" placeholder="'+(data.has_password?'已配置，留空保留原密码':'未配置')+'"':'spellcheck="false" placeholder="默认留空"')+'></div></div>';
  const number=(key,label,help,min)=>'<div class="setting-row"><div><label class="setting-label" for="dav-'+key+'">'+label+'</label><p class="setting-description">'+help+'</p></div><div class="setting-control"><input id="dav-'+key+'" name="'+key+'" type="number" step="1" min="'+min+'" value="'+c[key]+'" required></div></div>';
  target.innerHTML='<form id="webdav-form" class="panel"><div class="panel-heading"><div><h2>WebDAV 图床</h2><p>配置默认留空。保存后对新请求立即生效。</p></div><span class="badge neutral">'+(c.enabled?'已启用':'未启用')+'</span></div><div class="setting-row"><div><label class="setting-label" for="dav-enabled">启用 WebDAV 上传</label><p class="setting-description">启用后，URL 格式的图片会上传到 WebDAV，上传成功时返回图床地址。图片管理继续使用本地缩略图。</p></div><label class="toggle"><input id="dav-enabled" name="enabled" type="checkbox" '+(c.enabled?'checked':'')+'><span class="toggle-track"></span></label></div>'+
  '<div class="setting-row"><div><label class="setting-label" for="dav-upload-base64">Base64 结果也上传</label><p class="setting-description">默认关闭，Base64 请求直接从本地返回图片。仅在启用 WebDAV 上传时生效；开启后会先尝试上传一份，响应仍为 Base64。</p></div><label class="toggle"><input id="dav-upload-base64" name="upload_base64" type="checkbox" '+(c.upload_base64?'checked':'')+'><span class="toggle-track"></span></label></div>'+
  text('url','WebDAV URL','WebDAV 写入入口，填写完整 HTTP(S) 地址。上传使用直连，不经过生图代理。')+
  text('public_url','WebDAV 公开访问前缀','公开前缀需映射到根路径目录；返回地址为此前缀加日期和文件名，不再追加根路径。')+
  text('username','用户名','WebDAV Basic Auth 用户名。')+
  text('password','密码','留空保留已保存密码。密码不会出现在普通设置或配置导出中。',true)+
  '<div class="dav-clear"><label><input type="checkbox" name="clear_password"> 保存时清除已配置密码</label></div>'+
  text('root','WebDAV 根路径','相对于 WebDAV URL 的存储目录，例如 project/images；不能包含 .. 或以 / 开头。日期子目录自动创建。')+
  number('concurrency','WebDAV 上传并发','同时上传的图片数，独立于图片下载并发；名额占满时等待，等待消耗图片总预算。默认 16。',1)+
  number('timeout_seconds','单次上传超时（秒）','每次尝试包含目录创建和上传，默认 30 秒，也受图片请求总预算限制。',1)+
  number('retries','上传失败重试次数','同一图片额外上传的次数，不会重复生图。认证失败不重试；重试耗尽记录告警，并返回本地 URL 或 Base64；不重复生图，账号不扣分。',0)+
  '<div class="dav-actions"><button class="button primary" type="submit">保存 WebDAV 配置</button><button class="button" type="button" id="dav-test">测试已保存配置</button><button class="text-button" type="button" id="dav-reload">重新加载</button><span id="dav-status" class="small muted" role="status"></span></div><div id="dav-test-result" class="dav-test-result" role="status"></div><p class="small muted dav-footnote">手动或定时清理图片只清理本地副本，WebDAV 文件由图床服务管理。测试会创建一张小图，核对公开访问后删除测试文件。</p></form>';
  const form=$('#webdav-form');
  form.addEventListener('input',()=>{webdavDirty=true;setText('dav-status','有尚未保存的修改');});
  form.onsubmit=async event=>{event.preventDefault();if(state.demo){toast('演示模式不保存配置。');return;}
   const fields=new FormData(form),config={enabled:fields.has('enabled'),upload_base64:fields.has('upload_base64')};for(const key of ['url','public_url','root','username','password'])config[key]=fields.get(key);for(const key of ['concurrency','timeout_seconds','retries'])config[key]=Number(fields.get(key));
   const button=form.querySelector('[type="submit"]');button.disabled=true;
   try{const saved=await api('/admin/webdav',{method:'PUT',body:JSON.stringify({revision:data.revision,config,clear_password:fields.has('clear_password')})});if(session!==state.sessionVersion)return;state.revision=saved.revision;webdavDirty=false;toast('WebDAV 配置已保存并生效。');await renderWebDAV();}catch(e){if(session===state.sessionVersion)setText('dav-status',e.message);}finally{if(button.isConnected)button.disabled=false;}
  };
  $('#dav-reload').onclick=()=>renderWebDAV();
  $('#dav-test').onclick=async()=>{if(state.demo){toast('演示模式不连接图床。');return;}if(webdavDirty){toast('请先保存配置后再测试。');return;}
   const button=$('#dav-test'),result=$('#dav-test-result');button.disabled=true;result.textContent='正在测试上传、公开访问与删除…';
   try{const test=await api('/admin/webdav/test',{method:'POST',body:'{}',timeout:130000});if(session!==state.sessionVersion||!result.isConnected)return;result.replaceChildren();for(const [key,label] of [['upload','上传'],['public_access','公开访问'],['delete','删除测试文件']]){const row=document.createElement('p');row.textContent=label+'：'+(test[key].success?'成功':test[key].error||'失败');row.className=test[key].success?'success-text':'form-error';result.append(row);}}catch(e){if(result.isConnected)result.textContent=e.message;}finally{if(button.isConnected)button.disabled=false;}
  };
 }catch(e){if(version===webdavVersion&&session===state.sessionVersion)target.textContent=e.message;}
}
window.addEventListener('beforeunload',event=>{if(webdavDirty){event.preventDefault();event.returnValue='';}});




let historyData=null,historyVersion=0;
function displayMonitorHistory(){
 if(!historyData)return;
 const metric=$('#history-metric').value;
 state.samples=historyData.items.map(p=>({time:Date.parse(p.time),active:p.values[metric]||0,waiting:metric==='active_requests'?(p.values['upstream.download_waiting']||0):0}));
 drawChart();
 const peak=historyData.peaks[metric];
 const formatted=peak?(metric.includes('bytes')?bytes(peak.value):metric==='system.cpu_percent'?peak.value.toFixed(1)+'%':count(peak.value)):'—';
 setText('history-peak',peak?'峰值 '+formatted+' · '+date(peak.at):'暂无历史采样');
 setText('history-status','每桶 '+historyData.bucket_seconds+' 秒，显示桶内最大值；仅代表采样时刻，可能遗漏采样间的短暂尖峰。');
 const legend=$('.chart-legend');if(legend)legend.innerHTML='<span><i class="legend-dot coral-bg"></i>'+escapeHTML($('#history-metric').selectedOptions[0].text)+'</span>'+(metric==='active_requests'?'<span><i class="legend-dot purple-bg"></i>下载等待</span>':'');
}
async function refreshMonitorHistory(){
 const session=state.sessionVersion,version=++historyVersion,hours=$('#history-hours').value;
 try{const data=await api('/admin/monitor/history?hours='+hours);if(session!==state.sessionVersion||version!==historyVersion)return;historyData=data;displayMonitorHistory();}
 catch(e){if(session===state.sessionVersion&&version===historyVersion)setText('history-status',e.message);}
}
$('#history-hours').addEventListener('change',()=>{if(state.connected&&!state.demo)refreshMonitorHistory();});
$('#history-metric').addEventListener('change',displayMonitorHistory);


let proxyVersion=0;
async function renderProxy(){
 const target=$('#proxy-panel'),version=++proxyVersion,session=state.sessionVersion;
 target.textContent='正在读取代理配置…';if(state.demo){target.textContent='演示模式不读取或修改代理凭据。';return;}
 const current=()=>version===proxyVersion&&session===state.sessionVersion&&state.group==='proxy'&&target.isConnected;
 try{
  const data=await api('/admin/proxy');if(!current())return;
  target.innerHTML='<article class="panel access-section proxy-settings"><div class="panel-heading"><div><h2>代理设置</h2><p>所有上游请求统一选路，保存后对新会话生效。</p></div><span class="badge neutral" id="proxy-mode-badge"></span></div><form id="proxy-form" class="access-form"><label class="form-label" for="proxy-mode">连接方式</label><select class="key-input" id="proxy-mode"><option value="direct">全部直连</option><option value="proxy">全部走代理</option></select><p class="small muted" id="proxy-mode-note"></p><div class="proxy-list-label"><label class="form-label" for="proxy-list">代理地址</label><span class="small muted" id="proxy-count"></span></div><textarea class="key-input proxy-list" id="proxy-list" rows="7" spellcheck="false" autocomplete="off" aria-describedby="proxy-list-help" placeholder="http://127.0.0.1:7890&#10;http://user:password@host:port&#10;socks5://host:1080"></textarea><p class="small muted" id="proxy-list-help">每行一个，支持 HTTP、HTTPS、SOCKS5 / SOCKS5H；host:port 自动补全 HTTP，重复地址会合并。用户名或密码中的特殊字符需要 URL 编码。</p><div class="proxy-explanation"><strong>多代理如何使用</strong><p>新上游会话依次轮询代理，同一会话的校验、生成、上传与下载保持同一个代理地址。代理商若会轮换出口 IP，仍需在代理商侧配置粘性会话。</p><p>连通测试直接使用当前输入，无须先保存；每个地址最多等待 10 秒。HTTP 403 表示收到响应，但上游拒绝访问，不能视为可用。</p><p>此设置仅用于访问上游；WebDAV 图床保持独立连接，不经过这里配置的代理。</p></div><div id="proxy-status" class="form-error" role="status" aria-live="polite"></div><div class="save-actions proxy-actions"><button class="button primary" type="submit">保存并生效</button><button class="button" id="proxy-test" type="button">测试全部代理</button><button class="text-button" id="proxy-reload" type="button">重新加载</button></div></form><section class="proxy-results hidden" id="proxy-results" aria-label="代理连通测试结果"><div class="proxy-results-heading"><h3>连通测试</h3><span class="small muted" id="proxy-test-summary" aria-live="polite"></span></div><div class="table-wrap"><table><thead><tr><th>序号</th><th>代理地址</th><th>结果</th><th>HTTP</th><th>耗时</th><th>操作</th></tr></thead><tbody id="proxy-test-rows"></tbody></table></div></section></article>';
  const form=$('#proxy-form'),mode=$('#proxy-mode'),list=$('#proxy-list'),testButton=$('#proxy-test'),results=$('#proxy-results');
  mode.value=data.config.mode;list.value=(data.config.proxies||[]).join('\n');
  const proxies=()=>[...new Set(list.value.split(/\r?\n/).map(v=>v.trim()).filter(Boolean).map(v=>{if(!v.includes('://'))v='http://'+v;v=v.replace(/^([a-z][a-z0-9+.-]*):/i,(_,scheme)=>scheme.toLowerCase()+':');return v.replace(/^((?:https?|socks5h?):\/\/[^/]+)\/$/,'$1');}))];
  const config=()=>({mode:mode.value,proxies:proxies()});
  let busy=false,editVersion=0;
  const update=()=>{editVersion++;setText('proxy-count',proxies().length+' 个地址');setText('proxy-mode-badge',mode.value==='proxy'?'统一代理':'直连');setText('proxy-mode-note',mode.value==='proxy'?'账号校验、令牌续期、聊天、生图及上游文件上传下载均使用代理。':'全部上游请求直连；代理列表仍会保留，方便以后切换。');testButton.textContent=mode.value==='proxy'?'测试全部代理':'测试直连';if(!results.classList.contains('hidden')){results.classList.add('hidden');setText('proxy-status','输入已变化，请重新测试。');}};
  const lock=value=>{busy=value;for(const element of form.querySelectorAll('button,input,select,textarea'))element.disabled=value;for(const button of results.querySelectorAll('button'))button.disabled=value;};
  const display=rows=>{results.classList.remove('hidden');const passed=rows.filter(r=>r.success).length;setText('proxy-test-summary',passed+' / '+rows.length+' 个正常响应');$('#proxy-test-rows').innerHTML=rows.map((r,i)=>'<tr><td class="mono">'+r.index+'</td><td class="proxy-address"><span class="mono">'+escapeHTML(r.proxy)+'</span><p class="small muted">'+escapeHTML(r.message)+'</p></td><td><span class="badge '+(r.success?'success':r.reachable?'safety':'failed')+'">'+(r.success?'正常响应':r.reachable?'上游拒绝':'连接失败')+'</span></td><td class="mono">'+(r.http_status||'—')+'</td><td class="mono">'+r.elapsed_ms+' ms</td><td><button type="button" class="text-button" data-proxy-retest="'+i+'">重测</button></td></tr>').join('');for(const button of results.querySelectorAll('[data-proxy-retest]'))button.onclick=()=>run(Number(button.dataset.proxyRetest),rows);};
  const run=async(index=null,previous=[])=>{
   if(busy)return;const draft=config(),generation=editVersion;
   if(draft.mode==='proxy'&&!draft.proxies.length){setText('proxy-status','请先填写至少一个代理地址。');return;}
   const selected=index===null?draft:{mode:draft.mode,proxies:draft.mode==='proxy'?[draft.proxies[index]]:[]};
   lock(true);setText('proxy-status','正在测试'+(index===null?'当前输入':'第 '+(index+1)+' 个地址')+'…');
   try{const result=await api('/admin/proxy/test',{method:'POST',body:JSON.stringify({config:selected}),timeout:(Math.ceil((selected.mode==='direct'?1:selected.proxies.length)/8)*10+10)*1000});if(!current()||generation!==editVersion)return;let rows=result.results;if(index!==null){rows=[...previous];rows[index]={...result.results[0],index:index+1};}display(rows);setText('proxy-status','连通测试完成。结果仅验证到上游首页的连接，不使用账号、不生成图片。');}
   catch(e){if(current())setText('proxy-status',e.message);}
   finally{if(current())lock(false);}
  };
  mode.onchange=update;list.oninput=update;update();testButton.onclick=()=>run();
  $('#proxy-reload').onclick=()=>renderProxy();
  form.onsubmit=async event=>{event.preventDefault();if(busy)return;lock(true);setText('proxy-status','正在保存…');try{const saved=await api('/admin/proxy',{method:'PUT',body:JSON.stringify({revision:data.revision,config:config()})});if(!current())return;state.revision=saved.revision;toast('代理配置已保存，新会话生效。');await renderProxy();}catch(e){if(current())setText('proxy-status',e.message);}finally{if(current())lock(false);}};
 }catch(e){if(current())target.textContent=e.message;}
}

showConnection();restoreSession();


let modelVersion=0,modelTimer=null;
async function renderModels(){
 const target=$('#models-panel'),version=++modelVersion,session=state.sessionVersion;
 clearTimeout(modelTimer);target.textContent='正在读取模型配置…';
 const current=()=>version===modelVersion&&session===state.sessionVersion&&state.page==='settings'&&state.group==='models'&&state.connected;
 let data,dirty=false;
 const capLabels={image:'图片',chat:'对话',search:'搜索',file:'PPT / PSD / SVG'};
 const changeLabels={added:'新增',restored:'已恢复',updated:'已变更',missing:'本次未发现'};
 function status(message,error=false){const el=$('#models-status');if(el){el.textContent=message;el.classList.toggle('model-error',error);}}
 function poll(){clearTimeout(modelTimer);if(current()&&data.refreshing)modelTimer=setTimeout(load,1500);}
 async function load(){try{const next=await api('/admin/models/catalog');if(!current())return;if(dirty){data.refreshing=next.refreshing;data.running=next.running;showFetch();poll();return;}data=next;draw();poll();}catch(e){if(current()){status(e.message,true);if(!data)target.textContent=e.message;}}}
 function showFetch(){
  const s=data.config,run=data.running||s.last_fetch;
  const text=run?`${run.status==='running'?'正在拉取':run.status==='succeeded'?'拉取成功':'拉取失败'} · ${date(run.started_at)} · 已尝试 ${run.attempts?.length||0} 个账号${run.message?' · '+run.message:''}`:'尚未手动拉取；当前沿用初始模型配置。';
  $('#models-fetch-status').textContent=text;$('#models-fetch').disabled=data.refreshing||dirty;
  $('#models-attempts').innerHTML=(run?.attempts||[]).map(v=>`<li><span>${escapeHTML(v.email||v.account_id)}</span><span>${escapeHTML(v.code||'成功')} · ${duration(v.duration_ms)}${v.message?' · '+escapeHTML(v.message):''}</span></li>`).join('');
 }
 function updatePreview(){
  const s=data.config,known=new Set(s.catalog.filter(v=>v.present).map(v=>v.id));
  const enabled=s.mappings.filter(m=>m.enabled&&(!s.catalog_version||known.has(m.upstream_id)));
  $('#models-preview').textContent=enabled.length?enabled.map(v=>v.public_id||'（未命名）').join(' · '):'暂无可公开的模型';
  $('#models-save').textContent=dirty?'保存映射并生效':'保存映射';
 }
 function mappingRows(){
  const s=data.config,known=new Set(s.catalog.filter(v=>v.present).map(v=>v.id));
  $('#models-mappings').innerHTML=s.mappings.map((m,i)=>{
   const available=!s.catalog_version||known.has(m.upstream_id),reason=!m.enabled?'已手动停用':available?'可用':'本次目录未发现目标模型';
   const ids=[...new Set([...s.catalog.map(v=>v.id),m.upstream_id].filter(Boolean))];
   return `<article class="model-mapping" data-map="${i}"><div class="model-mapping-top"><span class="badge ${m.enabled&&available?'success':'neutral'}">${escapeHTML(reason)}</span><button class="text-button model-delete" data-index="${i}" type="button" aria-label="删除映射 ${escapeHTML(m.public_id)}">删除</button></div><div class="model-fields"><label>公开模型名称<input class="key-input" maxlength="128" data-field="public_id" value="${escapeHTML(m.public_id)}" placeholder="下游调用的 model"></label><label>实际上游模型${s.catalog_version?`<select class="key-input" data-field="upstream_id">${ids.map(id=>`<option value="${escapeHTML(id)}" ${id===m.upstream_id?'selected':''}>${escapeHTML(id)}${known.has(id)?'':'（本次未发现）'}</option>`).join('')}</select>`:`<input class="key-input" maxlength="128" data-field="upstream_id" value="${escapeHTML(m.upstream_id)}">`}</label></div><div class="model-caps">${Object.entries(capLabels).map(([key,label])=>`<label><input type="checkbox" data-cap="${key}" ${m.capabilities.includes(key)?'checked':''}>${label}</label>`).join('')}<label class="model-enabled"><input type="checkbox" data-field="enabled" ${m.enabled?'checked':''}>启用</label></div></article>`;
  }).join('')||'<p class="muted">还没有映射。选择左侧模型添加，或点击“新增映射”。</p>';
  updatePreview();
 }
 function draw(){
  const s=data.config;
  target.innerHTML=`<div class="model-toolbar panel"><div><h2>模型目录与映射</h2><p>仅点击拉取时访问上游；目录持久保存，不自动过期。拉取失败只切换账号，不刷新 AT。</p></div><div class="model-fetch-controls"><label>拉取切号上限<input id="models-retries" class="key-input" type="number" min="0" max="100" value="${s.switch_retries}"></label><button id="models-fetch" class="button" type="button">拉取上游模型</button></div><p class="small muted">切号上限指首次账号之后最多再尝试多少个账号；修改后保存生效。每个账号最多等待30秒。</p><p id="models-fetch-status" class="small" role="status" aria-live="polite"></p><details class="model-attempt-details"><summary>拉取账号与结果</summary><ul id="models-attempts"></ul></details></div><div class="models-columns"><section class="panel model-column"><div class="panel-heading"><div><h2>上游原始模型</h2><p>最近成功拉取 ${date(s.fetched_at)} · 目录版本 ${s.catalog_version}</p><p>${s.account_email?'本次使用账号：'+escapeHTML(s.account_email):'尚未拉取上游目录'}</p></div><span class="badge neutral">${s.catalog.filter(v=>v.present).length} 个</span></div><p class="small muted model-catalog-note">模型缺失仅表示本次账号的目录未包含它。缺失目标的映射会暂停，重新出现后按启用状态恢复。</p><div class="model-catalog-list">${s.catalog.map(v=>`<article class="model-catalog-item"><div><strong class="mono">${escapeHTML(v.id)}</strong>${v.change?`<span class="badge ${v.present?'coral-badge':'neutral'}">${changeLabels[v.change]||''}</span>`:''}<p>${escapeHTML(v.title||v.description||'')}</p></div><button class="text-button" type="button" data-add-model="${escapeHTML(v.id)}" ${v.present?'':'disabled'}>添加映射</button></article>`).join('')||'<div class="empty-cell">点击“拉取上游模型”获取此账号可用的模型。</div>'}</div><details class="model-raw"><summary>查看目录数据</summary><pre></pre></details></section><section class="panel model-column"><div class="panel-heading"><div><h2>下游公开模型</h2><p>调用方使用左侧名称，服务转发到对应上游模型。</p></div><button class="button" id="models-add" type="button">新增映射</button></div><div id="models-mappings"></div><div class="model-public-preview"><strong>/v1/models 当前公开预览</strong><p class="mono" id="models-preview"></p></div><div id="models-status" role="status" aria-live="polite"></div><div class="model-save-actions"><button class="text-button" id="models-reload" type="button">重新加载</button><button class="button primary" id="models-save" type="button">保存映射</button></div></section></div>`;
  $('.model-raw pre',target).textContent=JSON.stringify(s.raw||{},null,2);mappingRows();showFetch();
  $('#models-retries').addEventListener('input',()=>{dirty=true;s.switch_retries=Number($('#models-retries').value);showFetch();updatePreview();});
  $('#models-add').onclick=()=>add(s.catalog.find(v=>v.present)?.id||'');
  $$('[data-add-model]',target).forEach(b=>b.onclick=()=>add(b.dataset.addModel));
  $('#models-mappings').addEventListener('input',event=>{
   const row=event.target.closest('[data-map]');if(!row)return;const m=s.mappings[Number(row.dataset.map)],field=event.target.dataset.field,cap=event.target.dataset.cap;
   if(field)m[field]=field==='enabled'?event.target.checked:event.target.value;
   if(cap)m.capabilities=event.target.checked?[...new Set([...m.capabilities,cap])]:m.capabilities.filter(v=>v!==cap);
   dirty=true;updatePreview();showFetch();
  });
  $('#models-mappings').addEventListener('click',event=>{const button=event.target.closest('.model-delete');if(!button)return;s.mappings.splice(Number(button.dataset.index),1);dirty=true;mappingRows();showFetch();});
  $('#models-reload').onclick=()=>{dirty=false;load();};
  $('#models-save').onclick=async()=>{
   const retries=Number($('#models-retries').value);if(!Number.isInteger(retries)||retries<0||retries>100){status('切号上限应为0至100的整数。',true);return;}
   const button=$('#models-save');button.disabled=true;status('正在保存…');
   try{const next=await api('/admin/models/mappings',{method:'PUT',body:JSON.stringify({revision:s.revision,switch_retries:retries,mappings:s.mappings})});if(!current())return;data=next;dirty=false;draw();status('映射已保存，新请求立即生效。');poll();}catch(e){if(current()){status(e.message,true);button.disabled=false;}}
  };
  $('#models-fetch').onclick=async()=>{const button=$('#models-fetch');button.disabled=true;try{await api('/admin/models/catalog/refresh',{method:'POST',body:'{}'});if(!current())return;await load();}catch(e){if(current()){status(e.message,true);button.disabled=false;}}};
 }
 function add(id){data.config.mappings.push({public_id:'',upstream_id:id,capabilities:['chat'],enabled:true});dirty=true;mappingRows();showFetch();$('#models-mappings [data-map]:last-child input')?.focus();}
 await load();
}


function accountGroupOptions(selected,exclude=''){
 return accountGroupState.items.filter(g=>g.state==='active'&&g.id!==exclude).map(g=>`<option value="${escapeHTML(g.id)}" ${g.id===selected?'selected':''}>${escapeHTML(g.name)}</option>`).join('');
}
function currentAccountFilter(){const {search,...filters}=listParams('accounts');return {all_matching:true,q:search,...filters};}
async function loadAccountGroups(){
 if(!state.connected||state.demo)return;
 const data=await api('/admin/account-groups');accountGroupState.items=data.items;accountGroupState.total=data.total_accounts;accountGroupState.loaded=true;
 if(accountGroupState.selected&&!data.items.some(g=>g.id===accountGroupState.selected)) {accountGroupState.selected='';resetAccountSelection();}
 const select=$('#accounts-group');if(select){select.innerHTML=`<option value="">全部账号 · ${count(data.total_accounts)}</option>`+data.items.map(g=>`<option value="${escapeHTML(g.id)}">${escapeHTML(g.name)} · ${count(g.account_count)}${g.state==='deleting'?'（正在移出）':''}</option>`).join('');select.value=accountGroupState.selected;}
 const label=accountGroupState.items.find(g=>g.id===accountGroupState.selected)?.name||'全部账号';setText('account-group-context',`当前列表：${label} · 分组数量统计最多延迟 5 秒`);
}
function initAccountGroupsUI(){
 const toolbar=$('#accounts-import').parentElement;
 toolbar.insertAdjacentHTML('beforebegin','<div class="account-group-bar"><div class="group-navigation"><label for="accounts-group">账号分组</label><select id="accounts-group" class="group-input"><option value="">全部账号</option></select><button class="button small-button" id="accounts-manage-groups">管理分组</button></div><span class="small muted" id="account-group-context">分组不影响全局生图调度</span></div>');
 $('#accounts-group').addEventListener('change',event=>{accountGroupState.selected=event.target.value;resetAccountSelection();loadList('accounts',true);});
 $('#accounts-manage-groups').onclick=showAccountGroups;
 $('#account-selection-clear').insertAdjacentHTML('beforebegin','<button class="button small-button" id="account-selection-move" disabled>移动到分组</button>');
 $('#account-selection-move').onclick=()=>showMoveAccounts(accountSelectionPayload());
 $('#accounts-body').addEventListener('click',event=>{const button=event.target.closest('[data-group-account]');if(button)showMoveAccounts({ids:[button.dataset.groupAccount]});});
 const header=$('#page-accounts thead tr');header.lastElementChild.insertAdjacentHTML('beforebegin','<th>分组</th>');
 $('#account-summary').setAttribute('aria-label','全池运行概览，不受列表分组筛选影响');$('#account-summary').title='全池运行概览，不受列表分组筛选影响';
 $('#accounts-verify-all').textContent='刷新筛选额度';$('#accounts-refresh-at-all').textContent='刷新筛选 AT';$('#accounts-export').textContent='导出账号';$('#accounts-export').title='导出当前分组与筛选结果，可选完整 JSON 或账密2FA TXT';
}
async function showAccountGroups(){
 try{
  await loadAccountGroups();showDetail(`<h2>管理账号分组</h2><p>一个账号属于一个分组。分组用于整理来源，不改变热池、评分或生图选号。</p><button class="button primary" id="group-create">新增分组</button><div class="group-management-list">${accountGroupState.items.map(g=>`<article class="group-management-row"><div><strong>${escapeHTML(g.name)}</strong><span class="table-subtitle">${count(g.account_count)} 个账号${g.state==='deleting'?' · 正在移出账号':''}</span><p class="small muted">${escapeHTML(g.description||'暂无备注')}</p></div><div class="group-row-actions">${g.id==='ungrouped'?'<span class="badge neutral">内置分组</span>':`<button class="button small-button" data-edit-group="${escapeHTML(g.id)}" ${g.state!=='active'?'disabled':''}>编辑</button><button class="button small-button danger-button" data-delete-group="${escapeHTML(g.id)}">${g.state==='deleting'?'继续删除':'删除'}</button>`}</div></article>`).join('')}</div><div class="form-error" id="group-error" role="alert"></div>`,'ACCOUNT GROUPS');
  $('#group-create').onclick=()=>editAccountGroup();
  $$('[data-edit-group]').forEach(b=>b.onclick=()=>editAccountGroup(accountGroupState.items.find(g=>g.id===b.dataset.editGroup)));
  $$('[data-delete-group]').forEach(b=>b.onclick=()=>confirmDeleteAccountGroup(accountGroupState.items.find(g=>g.id===b.dataset.deleteGroup)));
 }catch(error){toast(error.message);}
}
function editAccountGroup(group){
 showDetail(`<h2>${group?'编辑':'新增'}分组</h2><label class="form-label" for="group-name">分组名称</label><input class="group-input" id="group-name" maxlength="160" value="${escapeHTML(group?.name||'')}"><label class="form-label" for="group-description">备注</label><textarea class="import-text group-description" id="group-description" maxlength="2000">${escapeHTML(group?.description||'')}</textarea><div class="form-error" id="group-error" role="alert"></div><div class="group-row-actions"><button class="button" id="group-back">返回</button><button class="button primary" id="group-save">保存分组</button></div>`,'ACCOUNT GROUP');
 $('#group-back').onclick=showAccountGroups;$('#group-save').onclick=async event=>{event.target.disabled=true;try{await api('/admin/account-groups'+(group?'/'+encodeURIComponent(group.id):''),{method:group?'PUT':'POST',body:JSON.stringify({name:$('#group-name').value.trim(),description:$('#group-description').value,revision:group?.revision||0})});await showAccountGroups();toast('分组已保存');}catch(error){setText('group-error',error.message);}finally{if(event.target.isConnected)event.target.disabled=false;}};
}
function confirmDeleteAccountGroup(group){
 showDetail(`<h2>删除「${escapeHTML(group.name)}」</h2><p>不会删除账号。该分组下的账号将分批移动到所选分组，再删除空分组。若有推送 Key 绑定，请先修改绑定或删除 Key。</p><label class="form-label" for="group-target">账号迁移目标</label><select class="group-input" id="group-target">${accountGroupOptions('ungrouped',group.id)}</select><div class="form-error" id="group-error" role="alert"></div><div class="group-row-actions"><button class="button" id="group-back">返回</button><button class="button danger-button" id="group-confirm-delete">移动账号并删除分组</button></div>`,'DELETE GROUP');
 $('#group-back').onclick=showAccountGroups;$('#group-confirm-delete').onclick=async event=>{event.target.disabled=true;try{const job=await api('/admin/account-groups/'+encodeURIComponent(group.id),{method:'DELETE',body:JSON.stringify({target_group_id:$('#group-target').value,revision:group.revision})});resetAccountSelection();showJob(job);refreshJobs();loadList('accounts',true);}catch(error){setText('group-error',error.message);}finally{if(event.target.isConnected)event.target.disabled=false;}};
}
async function showMoveAccounts(selection){
 try{
  await loadAccountGroups();showDetail(`<h2>移动账号分组</h2><p>${selection.all_matching?'移动当前分组与筛选条件下的全部 '+count(accountSelection.total)+' 个账号。':'移动所选 '+count(selection.ids.length)+' 个账号。'}账号凭据、评分和生图状态不变。</p><label class="form-label" for="move-group-target">目标分组</label><select class="group-input" id="move-group-target">${accountGroupOptions(accountGroupState.selected||'ungrouped')}</select><div class="form-error" id="group-error" role="alert"></div><button class="button primary" id="move-group-submit">确认移动</button>`,'MOVE ACCOUNTS');
  $('#move-group-submit').onclick=async event=>{event.target.disabled=true;try{const job=await api('/admin/accounts/move-group',{method:'POST',body:JSON.stringify({...selection,target_group_id:$('#move-group-target').value})});resetAccountSelection();showJob(job);refreshJobs();loadList('accounts',true);}catch(error){setText('group-error',error.message);}finally{if(event.target.isConnected)event.target.disabled=false;}};
 }catch(error){toast(error.message);}
}
function renderPushKeys(data){
 showDetail(`<h2>账号推送 Key</h2><p>每个 Key 对应一个目标分组。多个 Key 可共用分组，推送请求体不能覆盖归属。Key 仅能推送账号。</p><div class="detail-item"><span>GET 测试连接 / POST 推送 · X-API-Key 或 Bearer</span><strong class="mono">${escapeHTML(location.origin+data.path)}</strong></div><div class="group-push-toolbar"><button class="button primary" id="push-create">新增推送 Key</button><button class="button" id="push-reload">刷新列表</button></div><div class="group-management-list">${data.items.map(k=>`<article class="group-management-row push-key-row"><div class="push-key-info"><strong>${escapeHTML(k.name)} <span class="badge ${k.enabled?'success':'neutral'}">${k.enabled?'已启用':'已停用'}</span></strong><span class="table-subtitle">目标分组：${escapeHTML(k.group_name)} · 最近接收：${escapeHTML(date(k.last_push_at))}</span><input class="key-input" type="text" readonly aria-label="${escapeHTML(k.name)}的推送密钥" value="${escapeHTML(k.key)}" autocomplete="off"><span class="small muted">${k.key?'密钥明文展示，仅管理员可见。':'旧密钥无法读回，可编辑重新设置。'}</span></div><div class="group-row-actions"><button class="button small-button" data-copy-push="${escapeHTML(k.id)}">复制</button><button class="button small-button" data-edit-push="${escapeHTML(k.id)}">编辑</button><button class="button small-button" data-toggle-push="${escapeHTML(k.id)}">${k.enabled?'停用':'启用'}</button><button class="button small-button danger-button" data-delete-push="${escapeHTML(k.id)}">删除</button></div></article>`).join('')||'<p class="empty-group">尚无推送 Key，新增后即可按来源自动分组。</p>'}</div><div class="form-error" id="push-error" role="alert"></div><p class="small muted">重复账号保留当前使用的凭据。未分组账号可自动归组；已有其他分组的账号保留原归属并统计冲突。修改 Key 绑定不会搬迁历史账号。</p>`,'ACCOUNT PUSH KEYS');
 const find=id=>data.items.find(k=>k.id===id);$('#push-create').onclick=()=>editPushKey();$('#push-reload').onclick=showAccountPush;
 $$('[data-copy-push]').forEach(b=>b.onclick=async()=>{const key=find(b.dataset.copyPush).key;try{await navigator.clipboard.writeText(key);toast('已复制推送 Key');}catch{toast('请选中密钥文本后复制');}});
 $$('[data-edit-push]').forEach(b=>b.onclick=()=>editPushKey(find(b.dataset.editPush)));
 $$('[data-toggle-push]').forEach(b=>b.onclick=async()=>{b.disabled=true;const k=find(b.dataset.togglePush);try{await api('/admin/account-push/keys/'+encodeURIComponent(k.id),{method:'PUT',body:JSON.stringify({name:k.name,group_id:k.group_id,enabled:!k.enabled,revision:k.revision})});await showAccountPush();}catch(error){setText('push-error',error.message);b.disabled=false;}});
 $$('[data-delete-push]').forEach(b=>b.onclick=()=>{const k=find(b.dataset.deletePush);showDetail(`<h2>删除推送 Key</h2><p>删除「${escapeHTML(k.name)}」后，该 Key 将不能继续推送。已入库账号及分组不受影响。</p><div class="form-error" id="push-error" role="alert"></div><div class="group-row-actions"><button class="button" id="push-back">返回</button><button class="button danger-button" id="push-confirm-delete">确认删除</button></div>`,'DELETE PUSH KEY');$('#push-back').onclick=showAccountPush;$('#push-confirm-delete').onclick=async event=>{event.target.disabled=true;try{await api('/admin/account-push/keys/'+encodeURIComponent(k.id),{method:'DELETE',body:JSON.stringify({revision:k.revision})});await showAccountPush();}catch(error){setText('push-error',error.message);event.target.disabled=false;}};});
}
function editPushKey(key){
 showDetail(`<h2>${key?'编辑':'新增'}推送 Key</h2><label class="form-label" for="push-name">名称</label><input class="group-input" id="push-name" value="${escapeHTML(key?.name||'')}" placeholder="例如：主邮箱来源"><label class="form-label" for="push-group">目标分组</label><select class="group-input" id="push-group">${accountGroupOptions(key?.group_id||accountGroupState.selected||'ungrouped')}</select><label class="form-label" for="push-key">推送密钥（至少 16 个字符）</label><input class="key-input" type="text" id="push-key" value="${escapeHTML(key?.key||'')}" autocomplete="off" spellcheck="false"><button class="button small-button" id="push-generate">生成随机密钥</button><label class="form-label"><input type="checkbox" id="push-enabled" ${!key||key.enabled?'checked':''}> 启用</label><p class="small muted">密钥明文保存，重新打开仍可查看；编辑时留空保留原密钥。修改目标分组只影响之后的推送。</p><div class="form-error" id="push-error" role="alert"></div><div class="group-row-actions"><button class="button" id="push-back">返回</button><button class="button primary" id="push-save">保存</button></div>`,'PUSH KEY');
 $('#push-back').onclick=showAccountPush;$('#push-generate').onclick=()=>{$('#push-key').value=Array.from(crypto.getRandomValues(new Uint8Array(24)),b=>b.toString(16).padStart(2,'0')).join('');};
 $('#push-save').onclick=async event=>{event.target.disabled=true;try{await api('/admin/account-push/keys'+(key?'/'+encodeURIComponent(key.id):''),{method:key?'PUT':'POST',body:JSON.stringify({name:$('#push-name').value.trim(),key:$('#push-key').value,group_id:$('#push-group').value,enabled:$('#push-enabled').checked,revision:key?.revision||0})});await showAccountPush();toast('推送 Key 已保存');}catch(error){setText('push-error',error.message);}finally{if(event.target.isConnected)event.target.disabled=false;}};
}
