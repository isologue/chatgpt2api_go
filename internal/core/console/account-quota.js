// 额度汇总独立加载，不阻塞列表；翻页复用，筛选变化和手动刷新时重新统计。
export function installAccountQuotaSummary({api,$,count,getSession,isConnected,getFilters}){
 let version=0,key='',data=null,busy=false,controller=null;
 const parameters=filters=>new URLSearchParams({q:filters.search||'',status:filters.status||'',group_id:filters.group_id||'',route:filters.route||'',plan:filters.plan||'',credentials_complete:filters.credentials_complete||'',imported_from:filters.imported_from||'',imported_to:filters.imported_to||''});
 const set=(id,text)=>{const node=$('#'+id);if(node)node.textContent=text;};
 const render=(mode,summary=null)=>{
  $('#account-filter-summary')?.setAttribute('aria-busy',String(mode==='loading'));
  set('account-filter-total',summary?count(summary.total_accounts):'—');
  set('account-filter-quota',summary?(summary.available_accounts>0&&summary.available_quota_known_accounts===0?'—':count(summary.available_quota_total)):'—');
  set('account-filter-all-quota',summary?(summary.total_accounts>0&&summary.quota_known_accounts===0?'—':count(summary.quota_total)):'—');
  set('account-filter-unknown',summary?count(summary.quota_unknown_accounts):'—');
  set('account-filter-summary-status',mode==='loading'?'正在统计全部筛选结果…':mode==='error'?'统计失败，点击刷新账号列表重试':mode==='ready'?'已按当前筛选统计':'登录后统计');
 };
 const reset=()=>{version++;controller?.abort();controller=null;key='';data=null;busy=false;render('idle');};
 const load=async(filters,{force=false}={})=>{
  if(!isConnected()){reset();return;}
  const query=parameters(filters).toString();
  if(!force&&query===key&&(busy||data))return;
  controller?.abort();controller=new AbortController();
  const signal=AbortSignal.any([controller.signal,AbortSignal.timeout(10000)]);
  const current=++version,session=getSession();key=query;data=null;busy=true;render('loading');
  const fresh=()=>current===version&&getSession()===session&&isConnected()&&parameters(getFilters()).toString()===query;
  try{
   const result=await api('/admin/accounts/summary?'+query,{signal});
   if(!fresh())return;
   const integerKeys=['total_accounts','quota_known_accounts','quota_unknown_accounts','available_accounts','available_quota_known_accounts'];
   if(!result||!integerKeys.every(k=>Number.isSafeInteger(result[k])&&result[k]>=0)||!Number.isFinite(result.quota_total)||result.quota_total<0||!Number.isFinite(result.available_quota_total)||result.available_quota_total<0||result.quota_known_accounts+result.quota_unknown_accounts!==result.total_accounts||result.available_quota_known_accounts>result.available_accounts||result.available_accounts>result.total_accounts)throw new Error('Invalid quota summary');
   data=result;render('ready',result);
  }catch{
   if(fresh())render('error');
  }finally{
   if(current===version){busy=false;controller=null;}
  }
 };
 return {load,reset};
}
