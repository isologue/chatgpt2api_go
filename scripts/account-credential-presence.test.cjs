const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const source=fs.readFileSync('internal/core/console/app.js','utf8');
const html=fs.readFileSync('internal/core/console/index.html','utf8');
const start=source.indexOf('function tableColspan(');
const end=source.indexOf('function updatePagination(',start);
assert.ok(start>=0&&end>start);
const tbody={innerHTML:''};
const rows=[
 {id:'one',email:'one@example.invalid',has_password:true,has_totp:false},
 {id:'two',email:'two@example.invalid',has_password:false,has_totp:true},
 {id:'old',email:'old@example.invalid'},
];
const context={
 state:{lists:{accounts:{items:rows}}}, accountSelection:{allMatching:false,ids:new Set()},
 $:selector=>selector==='#accounts-body'?tbody:null, $$:()=>[],
 escapeHTML:s=>String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])),
 count:n=>String(n??0),date:()=>'',icon:()=>'',updateAccountSelectionUI(){},updatePagination(){},
};
vm.createContext(context);vm.runInContext(source.slice(start,end),context);
assert.equal(context.tableColspan('accounts'),14);
assert.equal(context.tableColspan('logs'),10);
assert.match(context.accountCredentialBadge(true,'密码'),/已保存/);
assert.match(context.accountCredentialBadge(false,'2FA 密钥'),/未保存/);
assert.match(context.accountCredentialBadge(undefined,'密码'),/未知/);
assert.match(context.accountCredentialBadge('false','密码'),/未知/);
assert.ok(!context.accountCredentialBadge(true,'<script>').includes('<script>'));
context.renderList('accounts');
const cells=[...tbody.innerHTML.matchAll(/<tr>(.*?)<\/tr>/g)].map(m=>[...m[1].matchAll(/<td\b[^>]*>(.*?)<\/td>/g)].map(cell=>cell[1]));
assert.equal(cells.length,3);
for(const row of cells)assert.equal(row.length,14,'all rows must align with table headings');
assert.match(cells[0][6],/已保存/);assert.match(cells[0][7],/未保存/);
assert.match(cells[1][6],/未保存/);assert.match(cells[1][7],/已保存/);
assert.match(cells[2][6],/未知/);assert.match(cells[2][7],/未知/);
const headers=html.match(/<section id="page-accounts"[\s\S]*?<thead><tr>(.*?)<\/tr><\/thead>/)[1];
assert.equal([...headers.matchAll(/<th\b/g)].length+1,14,'include dynamically added group heading');
assert.match(headers,/>密码<\/th>/);assert.match(headers,/>2FA<\/th>/);
context.state.lists.accounts.items=[];context.renderList('accounts');assert.match(tbody.innerHTML,/colspan="14"/);
console.log('PASS: password/2FA presence badges, unknown legacy values, escaped labels, aligned columns and empty-state colspan');
