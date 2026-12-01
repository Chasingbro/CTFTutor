import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import http from 'node:http';
import crypto from 'node:crypto';
import net from 'node:net';
import { fileURLToPath } from 'node:url';
import { spawn, spawnSync } from 'node:child_process';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const pg = 'ctf-sidebar-p6-pg';
const dbName = 'artex_test';
let ownedPgId;
const docker = args => spawnSync('docker', args, { encoding: 'utf8' });
const portFree = port => new Promise(resolve => {
  const s = net.createServer(); s.once('error', () => resolve(false));
  s.listen(port, '127.0.0.1', () => s.close(() => resolve(true)));
});
function identity() {
  const files = spawnSync('git', ['ls-files', '--cached', '--others', '--exclude-standard', '-z'], { cwd: root, encoding: 'utf8' }).stdout.split('\0');
  const source = crypto.createHash('sha256');
  for (const f of [...new Set(files)].filter(f => /^(agent|executor|db|server|web\/src)\//.test(f)).sort()) {
    const p = path.join(root, f); if (fs.existsSync(p) && fs.statSync(p).isFile()) source.update(f).update(fs.readFileSync(p));
  }
  const output = crypto.createHash('sha256');
  const walk = dir => { for (const e of fs.readdirSync(dir, { withFileTypes: true }).sort((a,b)=>a.name.localeCompare(b.name))) {
    const p=path.join(dir,e.name); if(e.isDirectory()) walk(p); else output.update(path.relative(root,p).replaceAll('\\','/')).update(fs.readFileSync(p));
  }};
  walk(path.join(root,'web/out'));
  return { source:source.digest('hex'), export:output.digest('hex'), pageMtime:fs.statSync(path.join(root,'web/out/ctf/challenges/new/index.html')).mtime.toISOString() };
}
let initialIdentity;
const results = [];
const record = (name, status, detail) => { results.push({ name, status, detail }); console.log(JSON.stringify(results.at(-1))); };
const pause = ms => new Promise(r => setTimeout(r, ms));
const sql = q => {
  const r = spawnSync('docker', ['exec', '-i', pg, 'psql', '-U', 'p6', '-d', dbName, '-At', '-v', 'ON_ERROR_STOP=1'], { input: q, encoding: 'utf8' });
  if (r.status) throw new Error('isolated SQL failed');
  return r.stdout.trim();
};
const quote = x => "'" + String(x).replaceAll("'", "''") + "'";
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'ctf-sidebar-p6-'));
let app, edge, frontend, ws;
const base = 'http://127.0.0.1:18787';
async function request(method, url, token, body) {
  const headers = token ? { Authorization: `Bearer ${token}` } : {};
  if (body && !(body instanceof FormData)) headers['Content-Type'] = 'application/json';
  const r = await fetch(base + url, { method, headers, body: body instanceof FormData ? body : body ? JSON.stringify(body) : undefined, signal: AbortSignal.timeout(10000) });
  const text = await r.text();
  let data; try { data = JSON.parse(text); } catch { data = {}; }
  return { code: r.status, data, text };
}
async function until(fn, ms = 20000) {
  const end = Date.now() + ms;
  while (Date.now() < end) { try { const v = await fn(); if (v) return v; } catch {} await pause(100); }
  throw new Error('condition timeout');
}
async function main() {
  const docs = spawnSync('node', [path.join(root,'scripts/check-docs.mjs')], { cwd:root, encoding:'utf8' });
  record('docs-gate', docs.status===0?'passed':'failed', (docs.stdout+docs.stderr).trim());
  if(docs.status!==0) throw new Error('docs gate failed');
  const forbidden=['CTF_LLM_PROVIDER','CTF_LLM_MODEL','CTF_LLM_BASE_URL','OPENAI_API_KEY','ANTHROPIC_API_KEY'];
  if(forbidden.some(k=>process.env[k])) throw new Error('model/key environment must be unset');
  for(const port of [18787,18789,55436]) if(!await portFree(port)) throw new Error(`preflight occupied port ${port}`);
  const existing=docker(['ps','-a','--filter',`name=^/${pg}$`,'--format','{{.ID}}']);
  if(existing.status!==0 || existing.stdout.trim()) throw new Error('Docker unavailable or same-name container exists; refusing reuse');
  const created=docker(['create','--name',pg,'--label','ctftutor.sidebar-smoke=true','-p','127.0.0.1:55436:5432','-e','POSTGRES_HOST_AUTH_METHOD=trust','-e','POSTGRES_USER=p6','-e',`POSTGRES_DB=${dbName}`,'postgres:16-alpine']);
  if(created.status!==0) throw new Error('temporary PG create failed');
  ownedPgId=created.stdout.trim();
  if(docker(['start',ownedPgId]).status!==0) throw new Error('temporary PG start failed');
  await until(()=>docker(['exec',ownedPgId,'pg_isready','-U','p6','-d',dbName]).status===0);
  initialIdentity=identity(); record('candidate-identity','passed',JSON.stringify(initialIdentity));
  const build = spawnSync('go', ['build', '-o', path.join(temp, 'ctftutor.exe'), './cmd/ctftutor'], { cwd: root, encoding: 'utf8' });
  if (build.status) throw new Error('backend build failed');
  fs.copyFileSync(path.join(root, 'start.bat'), path.join(temp, 'start.bat'));
  record('backend-build','passed',`go build ./cmd/ctftutor; SHA256=${crypto.createHash('sha256').update(fs.readFileSync(path.join(temp,'ctftutor.exe'))).digest('hex')}`);
  const env = { ...process.env, CTF_PG_DSN: `postgres://p6@127.0.0.1:55436/${dbName}?sslmode=disable`, CTF_CONFIG: path.join(temp, 'absent.json'), CTF_SKILL_DIR: path.join(temp, 'skills') };
  app = spawn('cmd.exe', ['/d', '/c', `start.bat -addr 127.0.0.1:18787 -data "${path.join(temp, 'data')}" -proxy ""`], { cwd: temp, env, windowsVerbatimArguments: true, stdio: ['ignore', 'pipe', 'pipe'] });
  let startup = '';
  app.stdout.on('data', b => { startup += b; }); app.stderr.on('data', b => { startup += b; });
  app.on('exit', code => console.log(JSON.stringify({event:'launcher-exit',code,listening:startup.includes('backend listening'),idle:startup.includes('engine idle'),configError:startup.includes('open stores')})));
  await until(async () => (await fetch(base + '/api/auth/status')).ok, 45000);
  record('service', 'passed', `current-source build; start.bat; 18787; isolated ${dbName}:55436; proxy disabled`);
  const password = crypto.randomBytes(24).toString('hex');
  const a = await request('POST', '/api/auth/init', '', { username: 'p6_a', password });
  if (a.code !== 200) throw new Error(`init ${a.code}`);
  const ta = a.data.token;
  const b = await request('POST', '/api/users', ta, { username: 'p6_b', password, role: 'owner' });
  if (b.code !== 201) throw new Error(`create B ${b.code}`);
  const tb = (await request('POST', '/api/auth/login', '', { username: 'p6_b', password })).data.token;
  const c = await request('POST', '/api/sidebar-assistant/conversations', ta, { title: 'P6 synthetic isolation' });
  const cid = c.data.conversation?.id ?? c.data.id;
  if (!cid) throw new Error(`conversation ${c.code}`);
  const prefix = `/api/sidebar-assistant/conversations/${cid}`;
  const image = new FormData();
  image.set('file', new Blob([Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=', 'base64')], { type: 'image/png' }), 'p6.png');
  const im = await request('POST', prefix + '/images', ta, image);
  const iid = im.data.image?.id ?? im.data.id;
  record('image-upload', iid ? 'passed' : 'failed', `HTTP ${im.code}`);
  const target = { pageKey: 'ctf', formKey: 'challenge_draft', instanceId: 'p6-instance', label: 'P6', route: '/ctf/challenges/new' };
  const fields = [{ fieldId: 'name', label: 'name', type: 'string', value: '', required: true }];
  const payload = { clientMessageId: 'p6-msg', target, baseRevision: 'p6-rev', fields, context: {}, text: '请整理题目名称', imageIds: iid ? [iid] : [], llm_profile_id: 0 };
  const m = await request('POST', prefix + '/messages', ta, payload);
  const rid = m.data.runId;
  if (!rid) throw new Error(`message ${m.code}`);
  const outcome = await until(async () => { const r = await request('GET', `/api/sidebar-assistant/runs/${rid}`, ta); return ['completed','failed','cancelled'].includes(r.data.run?.status) ? r.data.run.status : false; });
  record('real-model-web-image-python', 'blocked', `profiles=${sql('SELECT count(*) FROM llm_profiles;')}; inherited model/key env absent; observed run=${outcome}; no developer credentials copied`);
  const pid = crypto.randomBytes(16).toString('hex');
  const sid = crypto.randomBytes(16).toString('hex');
  const proposed = [{ fieldId: 'name', originalValue: '', suggestedValue: 'P6 synthetic', sourceIds: [sid], basis: 'extracted' }];
  sql(`UPDATE sidebar_runs SET status='completed' WHERE id=${quote(rid)}; INSERT INTO sidebar_sources(id,conversation_id,owner_id,run_id,kind,title,excerpt) VALUES(${quote(sid)},${quote(cid)},${a.data.user.id},${quote(rid)},'text','P6 synthetic source','P6 synthetic'); INSERT INTO sidebar_proposals(id,run_id,conversation_id,owner_id,target,base_revision,fields) VALUES(${quote(pid)},${quote(rid)},${quote(cid)},${a.data.user.id},${quote(JSON.stringify(target))},'p6-rev',${quote(JSON.stringify(proposed))}); INSERT INTO sidebar_events(event_id,run_id,seq,type,payload) SELECT ${quote(crypto.randomUUID())},${quote(rid)},COALESCE(MAX(seq),0)+1,'proposal',${quote(JSON.stringify({ id: pid, runId: rid, target, baseRevision: 'p6-rev', fields: proposed, status: 'pending', sources: [{id:sid,kind:'text',title:'P6 synthetic source',excerpt:'P6 synthetic'}] }))} FROM sidebar_events WHERE run_id=${quote(rid)};`);
  const matrix = [ ['GET', prefix], ['DELETE', prefix], ['GET', prefix + '/messages'], ['POST', prefix + '/messages', payload], ['GET', `/api/sidebar-assistant/runs/${rid}`], ['GET', `/api/sidebar-assistant/runs/${rid}/events`], ['POST', `/api/sidebar-assistant/runs/${rid}/cancel`], ['PATCH', `/api/sidebar-assistant/proposals/${pid}`, {status:'discarded'}], ['POST', prefix+'/images', image] ];
  if (iid) matrix.push(['GET',prefix+'/images/'+iid],['DELETE',prefix+'/images/'+iid]);
  for (const [method,url,body] of matrix) {
    const r = await request(method,url,tb,body);
    record(`owner-B ${method} ${url.replaceAll(cid,':conversation').replaceAll(rid,':run').replaceAll(pid,':proposal').replaceAll(iid??'__none__',':image')}`, r.code===404?'passed':'failed', `HTTP ${r.code}`);
  }
  const stream = await request('GET', `/api/sidebar-assistant/runs/${rid}/events`, ta);
  record('source-event-owner', stream.code===200 && stream.text.includes(sid)?'passed':'failed', `A SSE ${stream.code}; synthetic source visible only through owned event; B SSE tested 404; no standalone source route`);
  const list = await request('GET','/api/sidebar-assistant/conversations',tb);
  record('owner-B list', !list.text.includes(cid)?'passed':'failed',`HTTP ${list.code}; excludes A`);
  await browser(ta);
}
async function browser(token) {
  const out = path.join(root,'web','out');
  let synthetic = false;
  let browserRun;
  const writes = [];
  const responses=[];
  frontend = http.createServer(async (req,res)=>{
    if (req.url.startsWith('/api/') && !['GET','HEAD'].includes(req.method)) writes.push({method:req.method,path:req.url});
    if (synthetic && req.method==='POST' && /sidebar-assistant\/conversations\/[^/]+\/messages$/.test(req.url)) {
      const chunks=[];for await(const chunk of req) chunks.push(chunk);
      const body=JSON.parse(Buffer.concat(chunks));
      const r=await request('POST',req.url,token,body);
      const rid=r.data.runId;
      browserRun=rid;
      const cid=req.url.split('/')[4];
      const exists=rid ? sql(`SELECT count(*) FROM sidebar_runs WHERE id=${quote(rid)} AND conversation_id=${quote(cid)}`)==='1' : false;
      record('browser-new-session-send',r.code>=200&&r.code<300&&exists&&!req.url.includes('/undefined/')?'passed':'failed',`HTTP ${r.code}; real run=${!!rid}; DB run/conversation match=${exists}; undefined conversation=${req.url.includes('/undefined/')}; conversation=${cid}; run=${rid}`);
      if(rid) {
        await until(()=>['failed','completed'].includes(sql(`SELECT status FROM sidebar_runs WHERE id=${quote(rid)}`)));
        const pid=crypto.randomBytes(16).toString('hex');
        const p={id:pid,runId:rid,target:body.target,baseRevision:body.baseRevision,status:'pending',fields:[{fieldId:'name',originalValue:body.fields.find(f=>f.fieldId==='name').value,suggestedValue:'P6 local fill',sourceIds:[],basis:'transformed'}],sources:[]};
        sql(`UPDATE sidebar_runs SET status='completed',error='' WHERE id=${quote(rid)}; DELETE FROM sidebar_events WHERE run_id=${quote(rid)}; INSERT INTO sidebar_proposals(id,run_id,conversation_id,owner_id,target,base_revision,fields) SELECT ${quote(pid)},id,conversation_id,owner_id,target,base_revision,${quote(JSON.stringify(p.fields))} FROM sidebar_runs WHERE id=${quote(rid)}; INSERT INTO sidebar_events(event_id,run_id,seq,type,payload) VALUES(${quote(crypto.randomUUID())},${quote(rid)},1,'proposal',${quote(JSON.stringify(p))}),(${quote(crypto.randomUUID())},${quote(rid)},2,'run_finished','{"status":"completed"}');`);
      }
      res.setHeader('Content-Type','application/json');res.statusCode=r.code;res.end(JSON.stringify(r.data));return;
    }
    if (req.url.startsWith('/api/')) {
      const upstream=http.request(base+req.url,{method:req.method,headers:req.headers},r=>{responses.push({method:req.method,path:req.url,code:r.statusCode});res.writeHead(r.statusCode,r.headers);r.pipe(res)});
      upstream.on('error',()=>{res.statusCode=502;res.end()}); req.pipe(upstream); return;
    }
    const name = decodeURIComponent(req.url.split('?')[0]);
    let file=path.join(out,name);
    if (!file.startsWith(out)) {res.statusCode=403;res.end();return;}
    if(fs.existsSync(file)&&fs.statSync(file).isDirectory())file=path.join(file,'index.html');
    if(!fs.existsSync(file)){res.statusCode=404;res.end();return;}
    const ext=path.extname(file);res.setHeader('Content-Type',({'.html':'text/html','.js':'text/javascript','.css':'text/css','.svg':'image/svg+xml','.txt':'text/plain'})[ext]??'application/octet-stream');fs.createReadStream(file).pipe(res);
  });
  await new Promise(r=>frontend.listen(18789,'127.0.0.1',r));
  edge=spawn(process.env.CTF_BROWSER_BIN??'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe',['--headless=new','--disable-gpu','--remote-debugging-port=0',`--user-data-dir=${path.join(temp,'edge')}`,'about:blank'],{stdio:'ignore'});
  const port=await until(()=>{const p=path.join(temp,'edge','DevToolsActivePort');return fs.existsSync(p)&&fs.readFileSync(p,'utf8').split(/\r?\n/)[0]});
  const targets=await fetch(`http://127.0.0.1:${port}/json/list`).then(r=>r.json());
  ws=new WebSocket(targets.find(t=>t.type==='page').webSocketDebuggerUrl);
  await new Promise((r,j)=>{ws.addEventListener('open',r,{once:true});ws.addEventListener('error',j,{once:true})});
  const pending=new Map();let seq=0;
  ws.addEventListener('message',e=>{const m=JSON.parse(String(e.data));if(m.id&&pending.has(m.id)){const [r,j]=pending.get(m.id);pending.delete(m.id);m.error?j(new Error(m.error.message)):r(m.result)}});
  const send=(method,params={})=>new Promise((r,j)=>{const id=++seq;pending.set(id,[r,j]);ws.send(JSON.stringify({id,method,params}))});
  const ev=async expression=>{const r=await send('Runtime.evaluate',{expression,awaitPromise:true,returnByValue:true});if(r.exceptionDetails)throw new Error('browser JS exception');return r.result?.value};
  await send('Page.enable');await send('Runtime.enable');
  await send('Page.addScriptToEvaluateOnNewDocument',{source:`localStorage.setItem('artex_token',${JSON.stringify(token)});`});
  await send('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  const navigate=async route=>{await send('Page.navigate',{url:'http://127.0.0.1:18789'+route});await until(()=>ev("document.readyState==='complete'"));await pause(1500)};
  const click=async text=>{const point=await ev(`(()=>{const b=[...document.querySelectorAll('button')].find(b=>(b.textContent.trim()===${JSON.stringify(text)}||(${JSON.stringify(text)}==='撤销上次应用'&&b.textContent.trim().startsWith('撤销上次应用（'))));if(!b)return null;const r=b.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()`);if(!point)throw new Error('button unavailable: '+text);await send('Input.dispatchMouseEvent',{type:'mousePressed',button:'left',clickCount:1,...point});await send('Input.dispatchMouseEvent',{type:'mouseReleased',button:'left',clickCount:1,...point});await pause(400)};
  const typeInSidebar=async text=>{
    const point=await ev(`(()=>{const t=document.querySelector('textarea[aria-label="给填表副驾的说明"]');if(!t)return null;t.scrollIntoView({block:'center'});const r=t.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()`);
    if(!point)throw new Error('sidebar textarea absent');
    await send('Input.dispatchMouseEvent',{type:'mousePressed',button:'left',clickCount:1,...point});
    await send('Input.dispatchMouseEvent',{type:'mouseReleased',button:'left',clickCount:1,...point});
    await send('Input.insertText',{text});
    return ev(`(()=>{const t=document.querySelector('textarea[aria-label="给填表副驾的说明"]');return {active:document.activeElement===t,value:t?.value,dialog:!!document.querySelector('[role=dialog]')}})()`);
  };
  for(const route of ['/ctf/agent-hub']) {
    await navigate(route);
    if(route==='/ctf/agent-hub') await click('添加连接');
    if(route==='/ctf/platform') {
      await click('高级设置（平台接口与认证 · VPN 通道 · 入站 MCP 授权）');
      await ev("document.querySelector('[data-testid=adapter-new]')?.scrollIntoView()");
      await click('新建');
    }
    record('browser-page '+route,'passed',await ev("JSON.stringify({title:document.title,buttons:[...document.querySelectorAll('button')].map(b=>b.textContent.trim()).filter(Boolean),inputs:[...document.querySelectorAll('textarea')].map(e=>e.placeholder)})"));
    try {await click('让 AI 帮填');record('browser-entry '+route,'passed',await ev("JSON.stringify({sidebar:!!document.querySelector('[data-assistant-sidebar]'),dialog:!!document.querySelector('[role=dialog]'),text:document.querySelector('[data-assistant-sidebar]')?.innerText.slice(0,400)})"));
      if(route==='/ctf/agent-hub') {
        const focus=await typeInSidebar('P6 modal focus');
        record('modal-sidebar-keyboard',focus.active&&focus.dialog&&focus.value==='P6 modal focus'?'passed':'failed',JSON.stringify(focus));
      }
    }catch(e){record('browser-entry '+route,'failed',e.message);}
  }
  await navigate('/ctf/challenges/new');await click('让 AI 帮填');
  synthetic=true;
  const focus=await typeInSidebar('P6 synthetic local fill');
  record('challenge-sidebar-keyboard',focus.active&&focus.value==='P6 synthetic local fill'?'passed':'failed',JSON.stringify(focus));
  const originalInputs=await ev("[...document.querySelectorAll('input')].map(e=>e.value)");
  await pause(300);
  await click('发送');
  try { await until(()=>ev("!!document.querySelector('[data-slot=assistant-proposal-card]')")); }
  catch {
    record('synthetic-ui-diagnostic','blocked',await ev("JSON.stringify({text:document.querySelector('[data-assistant-sidebar]')?.innerText,textarea:document.querySelector('textarea[aria-label=\"给填表副驾的说明\"]')?.value})"));
    throw new Error('synthetic proposal unavailable');
  }
  const before=writes.length;
  await click('应用勾选字段');
  const filled=await ev("[...document.querySelectorAll('input')].some(e=>e.value==='P6 local fill')");
  const business=writes.slice(before).filter(w=>!w.path.startsWith('/api/sidebar-assistant/'));
  record('browser-local-fill-synthetic',filled&&business.length===0?'passed':'failed',`synthetic PG/SSE fixture, NOT model proof; local value=${filled}; business writes=${business.length}; total writes=${writes.length-before}`);
  await click('撤销上次应用');
  const restoredInputs=await ev("[...document.querySelectorAll('input')].map(e=>e.value)");
  const finalBusiness=writes.slice(before).filter(w=>!w.path.startsWith('/api/sidebar-assistant/'));
  record('browser-undo-synthetic',JSON.stringify(originalInputs)===JSON.stringify(restoredInputs)&&finalBusiness.length===0?'passed':'failed',`one undo click; exact original input values restored=${JSON.stringify(originalInputs)===JSON.stringify(restoredInputs)}; business writes apply+undo=${finalBusiness.length}`);
  const creation=responses.filter(r=>r.method==='POST'&&r.path==='/api/sidebar-assistant/conversations');
  record('browser-product-conversation',browserRun&&creation.length===1&&creation[0].code===201?'passed':'failed',JSON.stringify(creation));
  synthetic=false;
}
try { await main(); } catch(e) { record('harness','blocked',e.message);process.exitCode=1; }
finally {
  if(ws)ws.close();
  for(const child of [edge,app]) if(child?.pid&&child.exitCode===null) {
    const killed=spawnSync('taskkill',['/pid',String(child.pid),'/T','/F'],{encoding:'utf8'});
    record('owned-process-tree-cleanup',killed.status===0?'passed':'failed',`PID=${child.pid}; taskkill exit=${killed.status}`);
  }
  if(frontend) { frontend.closeAllConnections(); await new Promise(r=>frontend.close(r)); }
  if(ownedPgId) {
    const removed=docker(['rm','-f','-v',ownedPgId]);
    record('pg-cleanup',removed.status===0?'passed':'failed','only self-created container ID removed with anonymous volume');
  }
  try{fs.rmSync(temp,{recursive:true,force:true,maxRetries:10,retryDelay:200});record('runtime-cleanup',!fs.existsSync(temp)?'passed':'failed',`temporary runtime removed=${!fs.existsSync(temp)}`);}catch{record('runtime-cleanup','failed','temporary directory could not be fully removed: '+temp);}
  const remain=docker(['ps','-a','--filter','name=ctf-sidebar','--format','{{.Names}}']);
  record('container-final-check',remain.status===0&&!remain.stdout.trim()?'passed':'failed','remaining sidebar/python containers='+remain.stdout.trim().split('\n').filter(Boolean).length);
  for(const port of [18787,18789,55436]) record('port-free '+port,await portFree(port)?'passed':'failed','post-cleanup bind check');
  if(initialIdentity) {const end=identity();record('identity-stable',JSON.stringify(end)===JSON.stringify(initialIdentity)?'passed':'failed',JSON.stringify(end));}
  const counts=Object.fromEntries(['passed','failed','blocked','not_run'].map(s=>[s,results.filter(r=>r.status===s).length]));
  console.log('SUMMARY '+JSON.stringify(counts));
  if(counts.failed||counts.blocked||counts.not_run)process.exitCode=1;
}
