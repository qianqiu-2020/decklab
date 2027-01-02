'use strict';

const assert = require('node:assert/strict');

// The browser only talks to the demo. Hold every mutation here, including the
// reply which is deliberately lost, so that an accidental replay is visible.
module.exports = async function casePlan({evaluate,rpc,until,saveScreenshot,initialUser}) {
  const run = (fn,...args) => evaluate('(' + fn + ')(' + args.map(x=>JSON.stringify(x)).join(',') + ')');
  const click = selector => run(s=>document.querySelector(s).click(),selector);
  const press = (text,root='#case-plan-editor') => run((t,r)=>{
    const button=[...document.querySelectorAll(r+' button')].find(b=>b.textContent===t && b.checkVisibility());
    if (!button || button.disabled) throw Error('No button '+t+': '+document.querySelector(r).innerText.slice(-250));
    button.click();
  },text,root);
  const change = (s,v) => run((s,v)=>{
    const el=document.querySelector(s);
    el.value=v;
    el.dispatchEvent(new Event('input',{bubbles:true}));
    el.dispatchEvent(new Event('change',{bubbles:true}));
  },s,v);
  const waitText = (s,t) => until(()=>run((s,t)=>document.querySelector(s)?.innerText.includes(t),s,t),t);
  const size = width=>rpc('Emulation.setDeviceMetricsOverride',{width,height:width<600?844:920,deviceScaleFactor:1,mobile:false});
  const snapshot = async name=>{
    const over=await run(()=>[...document.querySelectorAll('#board-tests-dialog,.case-split,.case-work,.plan-scroller,.plan-row,.plan-footer,.plan-step-config,.plan-attempts,.plan-image,.plan-image-receipt')]
      .filter(e=>e.checkVisibility() && e.scrollWidth>e.clientWidth+2).map(e=>e.className||e.id));
    if (saveScreenshot) {
      await evaluate('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))');
      await saveScreenshot('case-plan-'+name+'.png');
    }
    assert.deepEqual(over,[],name+' layout');
  };
  const fixture = (archive=[])=>{
    const original=window.fetch.bind(window);
    const f=window.planFixture={start:[],queries:[],unexpected:[],previews:[],tasks:archive};
    const image={id:'a'.repeat(24),sha256:'b'.repeat(64),name:'桌面候选版.img',state:'ready',preparation_task:{state:'completed'}};
    const item={id:'shell-'+'b'.repeat(24),kind:'shell',revision:3,get name(){return f.ota?'应用 OTA 更新并核对版本与用户数据':'启动应用并核对进程';},timeout:20,commands:[{command:'true'}]};
    const releaseChecks=[
      {id:'SYS-09',mode:'titanx',title:'内存测试'},
      {id:'GUI-07',mode:'local-desktop',title:'文本编辑器图形界面'},
      {id:'MAN-01',mode:'manual',title:'键鼠实物抽测'},
    ];
    const setup=['GUI-01','GUI-02','GUI-03','GUI-17'].map((id,i)=>({id,mode:'setup',title:'首次设置 '+(i+1)}));
    const login=['GUI-27','GUI-25','GUI-26','GUI-28'].map((id,i)=>({id,mode:'login',title:'登录 '+(i+1)}));
    const desktop=['GUI-05','GUI-06','GUI-08','GUI-09','GUI-10','GUI-11','GUI-16',
      'GUI-13','GUI-15','GUI-18','GUI-19','GUI-20','GUI-21','GUI-12'].map((id,i)=>({id,mode:'desktop',title:'桌面 '+(i+1)}));
    releaseChecks.push(...setup,...login,...desktop);
    const verifyItem={...item,id:'shell-'+'a'.repeat(24),name:'核对候选镜像、内核与包清单'};
    const flashed={task_id:'3'.repeat(24),name:'Debian-test.img.xz',sha256:'d'.repeat(64),kernel:'6.12.1-test',system_disk:'scsi:0',
      version_id:'13',firmware_sha256:'f'.repeat(64),case_id:verifyItem.id,case_revision:verifyItem.revision};
    f.templates=[];f.saves=[];f.caseQueries=0;
    f.readCatalog=[];f.downloads=[];f.prepared=[];
    f.imageOperations=[];
    const names={flash:'刷写系统镜像',shell:item.name,check:'核对操作系统',titanx:'软件重启与唤醒',visual:'检查应用窗口与标题'};
    const response=(data,status=200)=>Promise.resolve(Response.json(data,{status}));
    window.fetch=(input,init)=>{
      const url=new URL(input instanceof Request? input.url:input,location.href);
      const path=url.pathname,query=Object.fromEntries(url.searchParams);
      if (path==='/api/access' && f.held) return original(input,init).then(async data=>{
        const access=await data.json();
        f.ownerAccess=true;
        return Response.json({...access,board_recovery_authorized:true});
      });
      if (path==='/api/case-plans') {
        const {action,template,plan,request_id,key,serial,connection_id,review,confirm_flash}=JSON.parse(init.body);
        const target={key,serial,connection_id};
        const written=serial==='DEMO-001' ? {...flashed,task_id:'4'.repeat(24),name:'Debian-K1.img.xz',
          system_disk:'mmc:0',sha256:'e'.repeat(64)} : flashed;
        if (action==='template') {
          if (request_id || review || plan || confirm_flash) f.unexpected.push('template writes');
          f.templates.push(template);
          if (template.verify_case) f.unexpected.push('manual check');
          const image=template.auto_image ? f.noImage ? null : written : undefined;
          const steps=[{kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180,
            ...(image && {image_task_id:image.task_id})}];
          const verify=()=>image && steps.push({kind:'shell',case_id:image.case_id,case_revision:image.case_revision,
            image_task_id:image.task_id,channels:['adb']});
          const local=template.suite==='local-desktop';
          verify();
          if(['setup','login','desktop','check'].includes(template.suite)){
            if (serial!==(template.chip==='K1'?'DEMO-001':'DEMO-002')) return response({error:'Wrong demo board'},409);
            const group={setup,login,desktop,check:[]}[template.suite];
            const chosen=template.checks || group.map(c=>c.id);
            const selected=group.filter(c=>chosen.includes(c.id)).map(c=>{
              const stage=c.mode==='desktop'?'team-login-desktop':'team-'+c.mode;
              const step=steps.push({kind:'visual',stage,desktop_transport:'usb',case_id:'TX-'+(31+group.indexOf(c)),
                case_code:'CASE_'+c.id,visual_sha256:'a'.repeat(64),catalogue_revision:'c'.repeat(64)});
              return {...c,step,project:f.groupProject||'K3'};
            });
            if (selected.length) verify();
            if (f.swapSetup) selected.reverse();
            if (f.mixedProject) selected.at(-1).project='K1';
            if (f.staleRevision) steps.find(s=>s.kind==='visual').catalogue_revision='f'.repeat(64);
            return response({...target,template_id:template.id,chip:template.chip,suite:template.suite,
              plan:{name:'Debian '+template.chip+' · '+template.suite,steps},
              coverage:{catalogue_count:releaseChecks.length,image,verify_case:!!image,selected,
                excluded:{other_phases:releaseChecks.filter(c=>!chosen.includes(c.id)).map(c=>c.id)}}});
          }
          const row={...releaseChecks[local?1:0],step:steps.length+1};
          if (local) {
            steps.push({kind:'visual',stage:'login-desktop',desktop_transport:'usb',case_id:row.id,catalogue_revision:'c'.repeat(64)});
          } else {
            row.project=f.smokeProject||'Debian';row.requires='memtester';
            steps.push({kind:'titanx',case_id:'21',case_code:'MEMORY',project:row.project,rounds:1,board_script_sha256:'b'.repeat(64)});
          }
          verify();
          if (f.corruptVerify) steps.at(-1).channels=['ssh'];
          return response({...target,template_id:template.id,chip:template.chip,suite:template.suite,
            plan:{name:'Debian '+template.chip+' · '+row.title,steps},
            coverage:{catalogue_count:releaseChecks.length,image,verify_case:!!image,selected:[row],excluded:{
              manual_sampling:['MAN-01'],other_phases:[local?'SYS-09':'GUI-07',...releaseChecks.slice(3).map(c=>c.id)]}}});
        }
        if(action==='preview' && /^Debian K[13] · /.test(plan.name)){
          f.visualPlan=plan;
          const steps=plan.steps.map((s,i)=>{
            if (s.kind==='flash') return {...s,skip_ec:!!s.skip_ec,image:f.prepared.find(row=>row.id===s.artifact_id) || image,
              firmware:f.prepared.find(row=>row.id===s.firmware_artifact_id)};
            if (s.after_flash) return {...s,chip:serial==='DEMO-001'?'K1':'K3',after_flash:f.omitAfter?undefined:true};
            if (s.kind==='check' && s.image_task_id) return {...s,image:{...written,...f.changedImage}};
            if (s.kind!=='visual') return s;
            const release_check=s.case_id==='TX-4990'?s.case_id:s.case_code.slice(5);
            const project=s.case_id==='TX-4990' ? 'Debian' : f.groupProject || 'K3';
            const info={...s,code:s.case_id==='TX-4990'?'DEBIAN_OS_DEBIAN_FCITX_0001':s.case_code,personal:true,target:'desktop',
              project,
              required_system:'debian',required_desktop:'gnome',execution_mode:'ai_visual',
              ...(project==='Debian' ? (serial==='DEMO-001' ? {chip:'K1',device_code:'example:3'} : {chip:'K3',device_code:'example:2'}) :
                serial==='DEMO-001' && {chip:'K1',device_code:'example:3',release_check})};
            if (plan.steps[i+1]?.kind==='visual' && s.stage!=='team-setup')
              info.session_handoff=s.stage==='team-login'?(release_check==='GUI-27'?'verify-empty':'logout'):'lock';
            return info;
          });
          const first=steps.find(s=>s.kind==='visual');
          if (f.movedSetup) first.device_code='example:4';
          if (f.changedPreview) Object.assign(first,f.changedPreview);
          return response({...target,steps,review:'visual-preview',writes_disk:steps.some(s=>s.kind==='flash')});
        }
        if (action==='preview' && plan.steps[0]?.kind==='mixed') {
          const m=f.mixed;
          if (plan.steps[0].case_id!==m.id || plan.steps[0].case_revision!==m.revision) f.unexpected.push('stale mixed');
          const steps=m.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],case_id:s.case_id,revision:s.case_revision,
            mixed_id:m.id,mixed_name:m.name,mixed_revision:m.revision,mixed_step:i+1}));
          if (f.staleMixed) steps[1].mixed_revision--;
          const expanded_steps=structuredClone(m.steps);
          if (f.replacedMixed) expanded_steps[0].case_id='shell-'+'6'.repeat(24);
          return response({...target,steps,expanded_steps,review:'mixed-preview',writes_disk:false});
        }
        if (action==='preview' && plan.team_batches) {
          const steps=plan.steps.map((s,i)=>({...s,code:s.case_code,personal:true,target:'board',
            device_code:'pc-example:1',execution_mode:'script',script_sha256:s.board_script_sha256,
            total_rounds:s.rounds,team_batch:1,batch_index:i+1}));
          if (f.staleBatch==='device') steps[1].device_code='pc-example:2';
          if (f.staleBatch==='hash') steps[1].script_sha256='4'.repeat(64);
          return response({...target,steps,team_batches:f.staleBatch==='legacy'?undefined:plan.team_batches,
            review:'batch-preview',writes_disk:false});
        }
        if (action==='preview' && plan.steps[1]?.temporary_upload) {
          const steps=plan.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],target:'board',code:s.case_code,project:s.project,
            case_id:s.case_id,revision:s.case_revision,execution_mode:'script',script_sha256:s.board_script_sha256,
            temporary_role:['prepare','test','cleanup'][i],temporary_command_sha256:i!==1?'b'.repeat(64):undefined,
            temporary_upload:{...plan.steps[1].temporary_upload}}));
          if (f.staleUpload) steps[2].temporary_upload.sha256='0'.repeat(64);
          return response({...target,steps,review:'upload-preview',writes_disk:false});
        }
        const steps=plan.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],...(s.kind==='flash' && {image,
          skip_ec:!!s.skip_ec,target_storage:s.target_storage,verify:s.verify}),
          ...(s.kind==='visual' && {desktop_transport:s.desktop_transport,code:s.case_code,required_system:'debian',required_desktop:'gnome'}),
          ...(s.stage==='team-login' && plan.steps[i+1]?.stage==='team-login-desktop' && {session_handoff:'lock'}),
          ...(s.kind==='titanx' && {target:'pc',execution_mode:'script',script_channels:['serial'],code:s.case_code,
            case_id:s.case_id,project:s.project,script_sha256:s.script_sha256,...(serial==='DEMO-001' && {effective:true})})}));
        if (action==='preview') {
          f.previews.push(target);
          if (f.mismatch==='ec') steps[0].skip_ec=false;
          if (f.mismatch==='usb') delete steps[3].desktop_transport;
          if (f.mismatch==='missing') delete steps[4].session_handoff;
          if (f.mismatch==='logout') steps[4].session_handoff='logout';
          if (f.mismatch==='extra') steps[3].session_handoff='lock';
          if (f.mismatch==='code') steps.at(-1).code='OTHER';
          if (f.mismatch==='inactive') steps.at(-1).effective=false;
          if (f.mismatch==='invalidFlag') steps.at(-1).effective='true';
          if (f.mismatch==='wrongHash') steps.at(-1).script_sha256='f'.repeat(64);
          if (f.mismatch==='wrongTarget') steps.at(-1).target='board';
          return response({...target,steps,review:'review-'+serial,writes_disk:plan.steps.some(s=>s.kind==='flash')});
        }
        f.start.push({request_id,key,serial,connection_id,review,confirm_flash,plan});
        const id=String(f.start.length).repeat(24);
        const report=steps.slice(0,3).map((s,i)=>({...s,state:'completed',step:i+1,attempts:[]}));
        const a={started:1768022400000,finished:1768022401000,command_index:1};
        report[0].write_result='written';report[0].verify_result='verified';report[0].target_generation='demo-1';
        report[1].os_id='debian';
        report[1].dispatch_check='directory-recovered';report[1].directory_retries=1;
        report[2].attempts=[{...a,channel:'adb',status:'not-issued',reason:'transport-unavailable',request_id:id+'a'},
          {...a,started:a.started+1000,finished:a.finished+1400,channel:'serial',switched_from:'adb',exit_code:0,status:'completed',task_id:'f'.repeat(24),request_id:id+'b'}];
        const task={id,kind:'case-plan',state:'running',request_id,
          progress:{done:3,total:steps.length,degraded:true},targets:[target],board_targets:[serial],created:1768022400,
          result:{case_name:plan.name,case_plan:plan,report}};
        f.tasks.push(task);
        if (f.start.length===1) return Promise.reject(new Error('lost acknowledgment'));
        return response({...target,task_id:id,request_id},202);
      }
      if (path==='/api/task' && f.held && query.id===f.held.preparation_task.id) return response({task:f.held.preparation_task});
      if (path==='/api/image-prepare') {
        const q=JSON.parse(init.body), artifact=f.held, before=artifact?.preparation_task;
        f.imageOperations.push(q);
        if (before?.flash?.recovery_required && q.action==='recover' && q.task_id===before.id &&
            q.attempt_id===before.flash.attempt_id && q.confirm_stopped && q.reason==='模拟进程已退出') {
          before.flash.recovery_required=false;
          before.flash.recovery_confirmation={process_stopped_confirmed:true,actor:'web',reason:q.reason,attempt_id:q.attempt_id};
          artifact.state='ready';
          return response({task:before});
        }
        if (artifact?.state==='ready' && q.id===artifact.id && before?.state==='interrupted') {
          const {id,name,sha256}=artifact;
          artifact.preparation_task={id:'f'.repeat(24),kind:'image-prepare',state:'completed',result:{artifact:{id,name,sha256}}};
          return Promise.reject(new Error('lost preparation reply'));
        }
        return response({error:'unexpected preparation'},409);
      }
      if (path==='/api/tasks' && query.history==='cases') return response({tasks:f.tasks});
      if (path==='/api/task' && (query.id || query.request_id)) {
        f.queries.push(query);
        const t=f.tasks.find(t=>query.id ? query.id===t.id : query.request_id===t.request_id);
        if (!t) return response({error:'原任务不可读'},404);
        if (f.afterParent && t===f.tasks[1]) {
          const write={kind:'flash',artifact_id:'a'.repeat(24),firmware_artifact_id:'b'.repeat(24),target_storage:'scsi:0',skip_ec:true,verify:'required'};
          const gate={kind:'check',after_flash:true,channels:['adb'],systems:['debian']};
          const steps=[write,gate,{kind:'shell',case_id:item.id,case_revision:3}];
          const system={...flashed};
          delete system.case_id;delete system.case_revision;
          const attempts=[{channel:'flash',task_id:flashed.task_id,status:'completed',started:1,finished:2,request_id:'write'}];
          if (f.afterParent==='stale') attempts.push({...attempts[0],task_id:'4'.repeat(24),request_id:'next'});
          const report=[
            {...write,step:1,state:'completed',write_result:'completed',attempts,
              image:{id:write.artifact_id,name:system.name,sha256:system.sha256},
              firmware:{id:write.firmware_artifact_id,name:'Debian-Firmware.zip',sha256:f.afterParent==='wrong-fw'?'0'.repeat(64):system.firmware_sha256}},
            {...gate,step:2,state:'completed',image:system,os_id:'debian',image_version_matched:true,image_disk_matched:true}];
          return response({task:{...t,state:'cancelled',outcome:'observed',progress:{done:2,total:3},
            result:{case_plan:{name:f.afterParent==='wrong-fw'?'固件变更后取消':'刷机后取消',steps},report}}});
        }
        if (f.imageParent && t===f.tasks[1]) {
          const gate={kind:'check',image_task_id:flashed.task_id,channels:['adb'],systems:['debian']};
          const steps=[gate,{kind:'titanx',case_id:'21',case_code:'MEMORY',project:'Debian',rounds:1,board_script_sha256:'b'.repeat(64)}];
          const image={...flashed,task_id:f.imageParent==='old'?'1'.repeat(24):flashed.task_id};
          delete image.case_id; delete image.case_revision;
          return response({task:{...t,state:'cancelled',outcome:'observed',progress:{done:1,total:2},
            result:{case_plan:{name:'中断后核对镜像',steps},report:[{...gate,state:'completed',step:1,os_id:'debian',
              image,image_version_matched:true,image_disk_matched:true}]}}});
        }
        if (f.pinyinParent && t===f.tasks[1]) {
          const {step,marker,override}=f.pinyinParent;
          const report=[{...step,step:1,case_code:'DEBIAN_OS_DEBIAN_FCITX_0001',state:'completed',name:marker,
            pinyin_input_confirmed:true,...override}];
          return response({task:{...t,state:'completed',progress:{done:1,total:1},
            result:{case_name:marker,case_plan:{name:marker,steps:[step]},report}}});
        }
        return response({task:f.stale ? {...t,request_id:'not-this-request'} : t});
      }
      if (path==='/api/task-cancel') {
        const {id}=JSON.parse(init.body);
        const t=f.tasks.find(t=>t.id===id);
        if (!t || t.cancel_requested) f.unexpected.push('cancel');
        t.cancel_requested=true;
        t.state='cancelled';t.outcome='observed';
        return response({ok:true});
      }
      if (path==='/api/board-test-cases') {
        if (init?.method!=='POST') ++f.caseQueries;
        if (init?.method!=='POST') return response({cases:[item,verifyItem,...(f.mixed?[f.mixed]:[])]});
        const body=JSON.parse(init.body);
        if (body.target!=='mixed' || body.client_id || body.id!==f.mixed?.id || body.revision!==f.mixed?.revision) {
          f.unexpected.push('invalid catalogue save');
          return response({error:'unmatched write'},400);
        }
        f.saves.push(body);
        f.mixed={...body,kind:'mixed',revision:(body.revision||0)+1,id:'mixed-'+'e'.repeat(24)};
        if (f.saves.length===1) return Promise.reject(new TypeError('lost save response'));
        return response({case:f.mixed});
      }
      if (path==='/api/image-library') return response({artifacts:f.held ? [f.held,
        {...image,name:'Debian-13-Firmware-K3.tar.gz',size:2097152}, {...image,name:'Debian-13-GNOME-K1.tar.gz',size:1073741824}] : [image,...f.prepared]});
      if (path==='/api/image-catalog') {
        const dir=(name,base=query.path)=>({name,path:base+name+'/',kind:'directory'});
        f.readCatalog.push(query.path);
        const entries={'':[dir('k3'),dir('k1')],'k3/':[dir('daily'),dir('version')],'k1/':[dir('daily'),dir('version')],
          'k3/daily/':[dir('20240101'),dir('20240102')],'k1/version/':[dir('debian')],
          'k1/version/debian/':[dir('v1.0.2'),dir('v1.0.10')]}[query.path];
        if (entries) return response({entries});
        const pkg=name=>({name,kind:'package',path:query.path+name,url:'https://images.example.test/'+query.path+name});
        if (/^k3\/daily\/2024010[12]\/$/.test(query.path)) return response({entries:[
          pkg('Debian-13-GNOME-K3-'+query.path.split('/')[2]+'0600.tar.gz'),pkg('Debian-13-Firmware-K3-202401010555.tar.gz'),
          pkg('Debian-13-GNOME-K1.tar.gz'),pkg('Bianbu-Desktop-K3.tar.gz')]});
        if (/^k1\/version\/debian\/v/.test(query.path)) return response({entries:[pkg('Debian-13-GNOME-K1-'+query.path.split('/')[3]+'.tar.gz')]});
        return response({entries:[]});
      }
      if (path==='/api/image-download') {
        const {name,request_id}=JSON.parse(init.body);
        f.downloads.push(name);
        const id=String(f.downloads.length).repeat(24);
        const artifact={id,name,sha256:String(f.downloads.length).repeat(64),state:'ready'};
        const preparation_task={id:'e'.repeat(24),kind:'image-prepare',state:'completed',result:{artifact}};
        f.prepared.push({...artifact,preparation_task});
        return response({request_id,task:{id:'f'.repeat(24),kind:'image-download',state:'completed',
          targets:[{serial:'',connection_id:'image-downloads'}],result:{artifact,preparation_task}}});
      }
      if (path==='/api/visual-case-catalog') return response({revision:'c'.repeat(64),
        ...(query.template==='debian-release' && {debian_release_template:true,debian_release_image:!f.oldTemplate,debian_release_after_flash:!f.oldTemplate,
          release_checks:f.layers ? [...releaseChecks,{id:'FW-01',mode:'board',title:'固件检查'}] : releaseChecks}),
        ...(f.layers && {debian_release_layers:true,debian_release_full:!!f.layers.full,release_selection:f.layers}),
        debian_release_k1_setup:f.setup,debian_release_k1_login:f.login,debian_release_k1_desktop:f.desktop,
        debian_release_k1_pinyin:f.pinyin,pinyin_input_supported:f.input,
        desktop_usb_supported:!f.noUSB,session_handoff_supported:!f.noHandoff,
        ...(f.autoLogin && {test_user:'bianbu',initial_user_supported:true}),
        cases:[{id:'window',title:names.visual,session:'desktop'},
          ...(f.autoLogin ? [{id:'GUI-25',title:'正常登录',session:'login',login_action:'sign-in'}] : [])]});
      if (path==='/api/team-test-cases' && query.view==='detail' && query.id==='4990') {
        if (init?.body || query.serial!==(f.pinyinSerial || 'DEMO-001') || !query.connection_id || !query.key || query.case_code!=='DEBIAN_OS_DEBIAN_FCITX_0001')
          f.unexpected.push('unbound Pinyin lookup');
        return response({configured:true,mapped:true,case:{id:4990,code:'DEBIAN_OS_DEBIAN_FCITX_0001',name:'拼音输入',target:'desktop',
          project:'Debian',projects:[{code:'Debian'}],projects_explicit:true,device_code:query.serial==='DEMO-001'?'example:3':'example:2',device_state:'idle',
          personal:true,required_system:'debian',required_desktop:'gnome',review_status:2,reviewed:true,runnable:true,
          desktop_access:'allowed',desktop_usb_available:true,execution_mode:'ai_visual',prerequisite:'测试环境',
          steps:Array.from({length:10},()=>({command:'模拟步骤',expected:'模拟预期'})),
          visual_sha256:'ea7666cfa6073c6a6d5fc775eb9e91eef6bd9bc90a618558ce4b61529a5e0c83',...f.changedPinyin}});
      }
      if (path==='/api/team-test-cases') return response({configured:true,personal:true,plans:[],cases:[],total:0,page:1,page_size:20});
      if (path==='/api/task-start') { f.unexpected.push(path);return response({error:'unexpected'},400); }
      return original(input,init);
    };
    window.confirm=()=>true;
  };
  const open=async()=>{
    await click('#b-station-cases');
    await until(()=>evaluate('document.querySelector("#case-plan-tab")?.checkVisibility()'),'plan tab');
    await click('#case-plan-tab');
  };
  const root='#case-plan-editor',report='#case-plan-report';
  await size(1480);
  const fieldValue = async (label,value) => {
    await run((label,value)=>{
      const el=[...document.querySelectorAll('#case-plan-editor .plan-step-config label')]
        .find(row=>row.textContent.includes(label))?.querySelector('select');
      if (!el || ![...el.options].some(option=>option.value===value)) throw Error('Missing option for '+label);
      el.value=value;
      el.dispatchEvent(new Event('change',{bubbles:true}));
    },label,value);
  };
  if (initialUser) return require('./browser_initial_user')({
    ...initialUser,evaluate,rpc,until,saveScreenshot,fixture,run,click,press,waitText,open,root,report,size,fieldValue,
  });
  await run(fixture);
  await open();
  await click('.plan-board:nth-last-of-type(1) input');
  // Selecting a layer never starts a run. After reading an older catalogue,
  // a workstation must offer the original stages with no stale layer choice.
  await run(()=>{
    planFixture.layers={rounds:{'RBT-01':3,'PWR-02':10,aging:500},groups:{smoke:21,system:22},batch:['SYS-08','SYS-09','SYS-11','TX-13','TX-14','TX-15','TX-16','TX-17'],
      system:['TX-18','TX-19'],layers:[
        {key:'delivery',title:'镜像交付与安装'},
        {key:'kernel',title:'固件与内核',group_id:31,checks:['FW-01'],daily:['SYS-09']},
        {key:'io',title:'存储与网络',group_id:32,checks:['NET-01']},
        {key:'system',title:'基础系统与软件包',group_id:33,checks:['SYS-01'],station:['system']},
        {key:'media',title:'图形与多媒体',group_id:34,checks:['GPU-01']},
        {key:'desktop',title:'桌面与应用',group_id:35,checks:['APP-01'],station:['setup','pinyin','desktop']},
        {key:'power',title:'电源与稳定性',station:['aging']},
      ]};
  });
  await press('Debian 选测');
  await waitText(root,'每日功能与短测');
  await fieldValue('芯片与板载存储','K3');
  await fieldValue('检查范围','FW-01');
  await snapshot('layered-board');
  await size(390);
  await run(()=>document.querySelector('#case-plan-editor .plan-step-config').scrollIntoView({block:'start'}));
  await snapshot('mobile-layered');
  await size(1480);
  await fieldValue('芯片与板载存储','K1');
  await fieldValue('用例组','daily-batch');
  await waitText(root,'八项合批');
  await fieldValue('系统层级','power');
  const dailyPower=async()=>{
    await waitText(root,'每块板执行软件重启 3 次，连续完成 10 次系统深度挂起和定时唤醒');
    assert.equal(await run(()=>/生成计划草稿|每项老化轮数|500 轮/.test(document.querySelector('#case-plan-editor').innerText)),false);
  };
  await dailyPower();
  await fieldValue('芯片与板载存储','K3');
  await dailyPower();
  await snapshot('layered-daily-power');
  await size(390);
  await run(()=>document.querySelector('#case-plan-editor .plan-step-config').scrollIntoView({block:'start'}));
  await snapshot('mobile-layered-power');
  await size(1480);
  await fieldValue('测试范围','release');
  await waitText(root,'默认各 500 轮');
  await waitText(root,'硬复位、内核直接挂起各 1 次');
  assert.equal(await run(()=>document.querySelector('#case-plan-editor .plan-step-config input[type="number"]').value),'500');
  await snapshot('layered-release-power');
  await fieldValue('测试范围','daily');
  await dailyPower();
  await fieldValue('芯片与板载存储','K1');
  await fieldValue('测试范围','release');
  await fieldValue('系统层级','system');
  const hasSystem=()=>run(()=>!!document.querySelector('#case-plan-editor option[value="system"]') &&
    !![...document.querySelectorAll('#case-plan-editor option')].find(o=>o.textContent.includes('系统专项')));
  assert.equal(await hasSystem(),false);
  await fieldValue('芯片与板载存储','K3');
  assert.equal(await hasSystem(),true);
  await fieldValue('用例组','system');
  await fieldValue('测试范围','daily');
  assert.equal(await hasSystem(),false);
  assert.deepEqual(await evaluate('planFixture.templates'),[]);
  await press('Debian 选测');
  // Both presets are one draft per board. Switching from a partial layer
  // back to a preset must discard the previous subset, never start a run.
  await run(()=>{
    const v=planFixture.layers;
    const rows=(suite,layer,group_id,checks)=>({suite,layer,group_id,checks});
    const ids=(prefix,n)=>Array.from({length:n},(_,i)=>prefix+'-'+i);
    v.full=[rows('daily-batch','kernel',v.groups.smoke,v.batch)];
    [7,8,10,4,9].forEach((n,i)=>{
      const l=v.layers[i+1];
      l.checks=ids('sample'+i,n);
      v.full.push(rows('board',l.key,l.group_id,l.checks));
    });
    v.full.push(rows('system','system',v.groups.system,v.system));
    for (const [i,[name,count]] of [['login',4],['desktop-basics',3],['desktop',14],['pinyin',1],
      ['applications',4],['appearance',3],['sound',5],['video-site',1]].entries()) {
      v.full.push(rows(name,'desktop',name==='video-site'?undefined:41+i,ids(name,count)));
    }
    v.full.push(rows('aging','power',51,['RBT-01','PWR-02']));
    for (const g of v.full.slice(6)) if (g.group_id) v.groups[g.suite]=g.group_id;
  });
  await press('Debian 选测');
  await waitText(root,'一份计划');
  await fieldValue('芯片与板载存储','K1');
  await waitText(root,'46 项');
  const completeScope=()=>run(()=>[...document.querySelectorAll('#case-plan-editor .plan-step-config select')].map(s=>s.value));
  assert.deepEqual((await completeScope()).slice(0,3),['K1','daily','all']);
  await snapshot('complete-daily');
  await fieldValue('系统层级','kernel');
  await fieldValue('测试范围','version');
  await waitText(root,'82 项');
  assert.deepEqual((await completeScope()).slice(0,3),['K1','version','all']);
  await fieldValue('芯片与板载存储','K3');
  await waitText(root,'84 项');
  await waitText(root,'各 500 轮');
  await snapshot('complete-version');
  await size(390);
  await run(()=>document.querySelector('#case-plan-editor .plan-step-config').scrollIntoView({block:'start'}));
  await snapshot('mobile-complete');
  await size(1480);
  await fieldValue('测试范围','daily');
  await waitText(root,'46 项');
  assert.equal(await run(()=>document.querySelector('#case-plan-editor').innerText.includes('500 轮')),false);
  assert.deepEqual(await evaluate('planFixture.templates'),[]);
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  assert.deepEqual((await completeScope()).slice(0,3),['K3','daily','all']);
  const store='#image-store-dialog';
  await run(()=>{
    planFixture.held={id:'2'.repeat(24),name:'Debian-13-GNOME-K3-202401020600.tar.gz',size:1073741824,sha256:'b'.repeat(64),state:'claimed',
      preparation_task:{id:'5'.repeat(24),kind:'image-prepare',state:'interrupted',outcome:'unknown',updated:1700000000,
        flash:{native_image_prepare:true,recovery_required:true,attempt_id:'6'.repeat(24),write_result:'not-started'}}};
    planFixture.oldPrompt=window.prompt;
    window.prompt=()=>'模拟进程已退出';
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await until(()=>evaluate('planFixture.ownerAccess'),'mock owner access for cache release');
  await fieldValue('系统来源','prepared');
  await waitText(root,'镜像准备中断');
  await size(390);
  await run(()=>document.querySelector('#case-plan-editor .plan-source').scrollIntoView({block:'center'}));
  await snapshot('mobile-preparation-held');
  assert.equal(await evaluate("document.querySelectorAll('#case-plan-editor .plan-source select')[1].disabled"),true);
  await press('打开已下载');
  await waitText(store,'查看恢复任务');
  await snapshot('mobile-preparation-downloads');
  await press('查看恢复任务',store);
  await waitText('#diagnostics-body','释放镜像占用');
  await snapshot('mobile-preparation-recovery');
  await press('释放镜像占用','#diagnostics-body');
  await waitText('#diagnostics-status','已释放镜像占用');
  await click('#diagnostics-close');
  await waitText(store,'重新准备镜像');
  await snapshot('mobile-preparation-retry');
  await press('重新准备镜像',store);
  await waitText('#is-list .is-row','已准备');
  await click('#is-close');
  await waitText(root,'选择系统包');
  assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#case-plan-editor .plan-source select')[1].options,o=>o.value)"),['','2'.repeat(24)]);
  assert.deepEqual(await evaluate('planFixture.imageOperations.map(q=>q.action || q.id)'),['recover','2'.repeat(24)]);
  assert.deepEqual(await evaluate('planFixture.downloads'),[]);
  await evaluate('delete planFixture.held; window.prompt=planFixture.oldPrompt; document.dispatchEvent(new Event("visibilitychange"))');
  await size(1480);
  assert.deepEqual(await evaluate('planFixture.templates'),[]);
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await fieldValue('系统来源','current');
  await press('Debian 选测');
  const queries=await evaluate('planFixture.caseQueries');
  await evaluate('planFixture.layers=null');
  await press('Debian 选测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('芯片与板载存储','K3');
  await fieldValue('测试阶段','smoke');
  await fieldValue('检查范围','SYS-09');
  await waitText(root,'切换测试范围不会刷机');
  await fieldValue('系统来源','previous');
  assert.equal(await evaluate('planFixture.caseQueries'),queries);
  assert.equal(await run(()=>document.querySelector('#case-plan-editor').innerText.includes('候选核版')),false);
  await snapshot('release-template');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  await waitText(root,'关联镜像 · Debian-test.img.xz');
  await waitText(root,'内核 6.12.1-test');
  await waitText(root,'启动盘类型 UFS / SCSI');
  await click(root+' .plan-step-config > summary');
  await waitText(root,'需提前准备 memtester');
  await waitText(root,'现场抽测');
  await snapshot('release-coverage');
  await size(390);await snapshot('mobile-release');await size(1480);
  await press('Debian 选测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('测试阶段','local-desktop');
  await fieldValue('检查范围','GUI-07');
  await waitText(root,'仅使用 USB');
  await press('生成计划草稿');
  await waitText(root,'仅 USB');
  const templates=await evaluate('planFixture.templates');
  assert.equal(templates.length,2);
  assert.deepEqual(templates[0],{id:'debian-release',chip:'K3',suite:'smoke',checks:['SYS-09'],
    auto_image:true});
  assert.equal(templates[1].desktop_transport,'usb');
  assert.deepEqual(templates[1].checks,['GUI-07']);
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await press('Debian 选测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('系统来源','previous');
  await evaluate('planFixture.corruptVerify=true');
  await press('生成计划草稿');
  await waitText(root,'生成的步骤与所选条件不一致');
  await evaluate('planFixture.corruptVerify=false');
  await press('关闭');
  await press('＋ 新建计划');
  const selectDemo = async serial => {
    await run(serial=>{
      for (const label of document.querySelectorAll('.plan-board')) {
        const box=label.querySelector('input');
        if(box.checked!==(label.querySelector('small').textContent===serial)) box.click();
      }
    },serial);
    assert.deepEqual(await evaluate("[...document.querySelectorAll('.plan-board input:checked')].map(x=>x.closest('label').querySelector('small').textContent)"),[serial]);
  };
  const sourceValue=()=>evaluate("document.querySelector('#case-plan-editor .plan-source select')?.value");
  const openCheck=async chip=>{
    await press('Debian 选测');
    await waitText(root,'芯片与板载存储');
    await fieldValue('芯片与板载存储',chip);
    await fieldValue('测试阶段','check');
    assert.equal(await sourceValue(),'current');
  };
  await selectDemo('DEMO-002');
  await openCheck('K3');
  assert.deepEqual(await evaluate('planFixture.readCatalog'),[]);
  await press('生成计划草稿');
  await waitText(root,'当前系统 · 不刷机，核对 Debian 系统标识');
  assert.equal(await evaluate('planFixture.templates.at(-1).auto_image'),undefined);
  await openCheck('K3');
  await fieldValue('系统来源','daily');
  await waitText(store,'Debian-13-GNOME-K3-202401020600.tar.gz');
  assert.equal(await evaluate("document.querySelector('#is-list').innerText.includes('GNOME-K1')"),false);
  assert.deepEqual(await evaluate('planFixture.downloads'),[]);
  await click('#is-close');
  await fieldValue('系统来源','current');
  assert.equal(await sourceValue(),'current');
  await fieldValue('系统来源','daily');
  await waitText(store,'Debian-13-GNOME-K3-202401020600.tar.gz');
  await change('#is-version','day:20240101');
  await waitText(store,'Debian-13-GNOME-K3-202401010600.tar.gz');
  await snapshot('daily-manual');
  await press('下载并使用',store);
  await waitText(root,'目标物理盘');
  assert.deepEqual(await evaluate('planFixture.downloads'),['Debian-13-GNOME-K3-202401010600.tar.gz']);
  assert(!await evaluate("planFixture.readCatalog.some(path=>path.includes('version'))"));
  assert.equal(await evaluate("[...document.querySelectorAll('.plan-step-config button')].find(e=>e.innerText==='生成计划草稿').disabled"),true);
  await fieldValue('目标物理盘','scsi:0');
  await press('更换镜像');
  await waitText(store,'Debian-13-GNOME-K3-202401020600.tar.gz');
  await click('#is-close');
  await waitText(root,'Debian-13-GNOME-K3-202401010600.tar.gz');
  assert.equal(await evaluate("[...document.querySelectorAll('.plan-source label')].find(e=>e.textContent.startsWith('目标物理盘')).querySelector('select').value"),'scsi:0');
  await snapshot('test-image');
  await size(390);
  await run(()=>document.querySelector('.plan-source').scrollIntoView({block:'start'}));
  await snapshot('mobile-test-image');await size(1480);
  await press('生成计划草稿');
  await waitText(root,'先刷指定镜像');
  await evaluate('planFixture.omitAfter=true');
  await press('核对计划');
  await waitText(root,'预检未确认本次刷机');
  await press('返回编辑');
  await evaluate('planFixture.omitAfter=false');
  await press('核对计划');
  await waitText(root,'同意写盘');
  const flashed=await evaluate('planFixture.visualPlan.steps');
  assert.equal(flashed.length,2);
  assert.equal(flashed[0].target_storage,'scsi:0');
  assert.equal(flashed[0].skip_ec,true);
  assert.equal(flashed[0].firmware_artifact_id,undefined);
  assert.equal(flashed[1].after_flash,true);
  await press('返回编辑');
  await evaluate('planFixture.ota=true');
  await press('＋ 添加步骤');
  await waitText(root,'应用 OTA 更新并核对版本与用户数据');
  await fieldValue('工位脚本与内置用例','shell-'+'b'.repeat(24));
  await openCheck('K3');
  await press('追加到当前计划');
  await waitText(root,'保留前 3 步');
  await press('核对计划');
  await waitText(root,'同意写盘');
  const upgrade=await evaluate('planFixture.visualPlan.steps');
  assert.deepEqual(upgrade.map(s=>s.kind),['flash','check','shell','check']);
  assert.deepEqual(upgrade.slice(0,2),flashed);
  assert.equal(upgrade[3].after_flash,undefined);
  assert.equal(upgrade[3].image_task_id,undefined);
  await snapshot('ota-preview');
  await evaluate('planFixture.ota=false');
  await press('返回编辑');
  await press('＋ 新建计划');
  await selectDemo('DEMO-001');
  await openCheck('K1');
  await fieldValue('系统来源','version');
  await waitText(store,'Debian-13-GNOME-K1-v1.0.10.tar.gz');
  await press('下载并使用',store);
  await waitText(root,'目标物理盘');
  assert.equal(await evaluate('planFixture.downloads.at(-1)'),'Debian-13-GNOME-K1-v1.0.10.tar.gz');
  await fieldValue('芯片与板载存储','K3');
  assert.equal(await sourceValue(),'current');
  await fieldValue('芯片与板载存储','K1');
  await fieldValue('系统来源','prepared');
  await waitText(root,'系统镜像');
  await fieldValue('系统镜像','2'.repeat(24));
  await fieldValue('目标物理盘','mmc:2');
  await press('生成计划草稿');
  await waitText(root,'先刷指定镜像');
  await press('核对计划');
  await waitText(root,'同意写盘');
  assert.equal(await evaluate('planFixture.visualPlan.steps[0].target_storage'),'mmc:2');
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await press('返回编辑');
  await press('配置');
  await press('改用当前系统');
  await press('核对计划');
  await waitText(root,'开始执行');
  const current=await evaluate('planFixture.visualPlan.steps');
  assert.deepEqual(current.map(s=>s.kind),['check']);
  assert.equal(current[0].after_flash,undefined);
  assert.equal(current[0].image_task_id,undefined);
  assert.equal(await evaluate("document.querySelector('#case-plan-editor').innerText.includes('同意写盘')"),false);
  await press('返回编辑');
  await press('＋ 新建计划');
  await selectDemo('DEMO-001');
  await press('Debian 选测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('芯片与板载存储','K1');
  await fieldValue('测试阶段','setup');
  assert.equal(await evaluate("!!document.querySelector('option[value=setup-all]')"),false);
  await press('关闭');
  await evaluate('planFixture.setup=true');
  await press('Debian 选测');
  await waitText(root,'芯片与板载存储');
  await waitText(root,'辅助功能菜单和语言搜索框');
  await snapshot('k1-observe');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  assert.deepEqual(await evaluate('planFixture.templates.at(-1).checks'),['GUI-01']);
  await press('Debian 选测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('检查范围','setup-all');
  await fieldValue('系统来源','previous');
  await evaluate('planFixture.swapSetup=true');
  await press('生成计划草稿');
  await waitText(root,'生成的步骤与所选条件不一致');
  await evaluate('planFixture.swapSetup=false');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 4 项');
  assert.deepEqual(await evaluate('planFixture.templates.at(-1).checks'),['GUI-01','GUI-02','GUI-03','GUI-17']);
  assert.equal(await evaluate('planFixture.templates.at(-1).desktop_transport'),'usb');
  await evaluate("planFixture.changedImage={sha256:'a'.repeat(64)}");
  await press('核对计划');
  await waitText(root,'关联镜像或检查内容已变化');
  await press('返回编辑');
  await evaluate("planFixture.changedImage=null");
  for(const moved of [true,false]){
    await evaluate('planFixture.movedSetup='+moved);
    await press('核对计划');
    await waitText(root,moved?'图形检查的板卡、项目、步骤或会话交接与草稿不一致':'K1 · example:3 · GUI-17');
    if(!moved) {
      await snapshot('k1-setup-preview');
      await size(390);
      await click(root+' .plan-image-receipt summary');
      await waitText(root,'启动盘类型 eMMC / SD');
      await waitText(root,'刷机任务 '+'4'.repeat(24));
      await waitText(root,'系统 SHA-256 '+'e'.repeat(64));
      await waitText(root,'固件 SHA-256 '+'f'.repeat(64));
      await snapshot('mobile-image-preview');
      await size(1480);
    }
    await press('返回编辑');
  }
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  // Cross-project checks are separate opt-ins. A legacy response, a string
  // marker, another chip or a non-USB route cannot enable a selection.
  const openRelease=async suite=>{
    await press('Debian 选测');
    await waitText(root,'芯片与板载存储');
    await fieldValue('测试阶段',suite);
  };
  const hasChoice=choice=>run(value=>!!document.querySelector('#case-plan-editor option[value="'+value+'"]'),choice);
  await openRelease('smoke');
  await fieldValue('检查范围','SYS-09');
  await evaluate("planFixture.smokeProject='K3'");
  await press('生成计划草稿');
  await waitText(root,'生成的步骤与所选条件不一致');
  await evaluate("planFixture.smokeProject='Debian'");
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  assert.equal(await evaluate('planFixture.templates.at(-1).chip'),'K1');
  await evaluate("planFixture.smokeProject=null");
  await evaluate("Object.assign(planFixture,{login:'true',desktop:1,pinyin:false,input:true})");
  for (const [suite,key] of [['login','login-all'],['desktop','desktop-all'],['check','TX-4990']]){
    await openRelease(suite);
    assert.equal(await hasChoice(key),false);
    await press('关闭');
  }
  for (const flag of ['noUSB','noHandoff']) {
    await run(k=>{Object.assign(planFixture,{login:true,desktop:true,pinyin:true,[k]:true});},flag);
    await openRelease('login');
    assert.equal(await hasChoice('login-all'),false);
    await fieldValue('测试阶段','desktop');
    assert.equal(await hasChoice('desktop-all'),false);
    await fieldValue('测试阶段','check');
    assert.equal(await hasChoice('TX-4990'),false);
    await press('关闭');
    await run(k=>{planFixture[k]=false;},flag);
  }
  const expectPreview=async (override,text)=>{
    await run(o=>{planFixture.changedPreview=o;},override);
    await press('核对计划');
    await waitText(root,override?'图形检查的板卡、项目、步骤或会话交接与草稿不一致':text);
    await press('返回编辑');
  };
  for (const [suite,order] of [
    ['login',['GUI-27','GUI-25','GUI-26','GUI-28']],
    ['desktop',['GUI-05','GUI-06','GUI-08','GUI-09','GUI-10','GUI-11','GUI-16',
      'GUI-13','GUI-15','GUI-18','GUI-19','GUI-20','GUI-21','GUI-12']],
  ]){
    await run(s=>{planFixture.login=s==='login';planFixture.desktop=s==='desktop';},suite);
    await openRelease(suite);
    await waitText(root,'选择完整检查前，请连接 USB 并退出已有图形会话。');
    assert.equal(await evaluate("[...document.querySelectorAll('#case-plan-editor button')].find(b=>b.textContent==='生成计划草稿').disabled"),true);
    await fieldValue('桌面通路','default');
    assert.equal(await hasChoice(suite+'-all'),false);
    await fieldValue('桌面通路','usb');
    await fieldValue('芯片与板载存储','K3');
    assert.equal(await hasChoice(suite+'-all'),false);
    await fieldValue('芯片与板载存储','K1');
    await fieldValue('检查范围',suite+'-all');
    await snapshot('k1-'+suite);
    for (const fault of ['swapSetup','mixedProject','staleRevision']){
      await run(f=>{planFixture[f]=true;},fault);
      await press('生成计划草稿');
      await waitText(root,'生成的步骤与所选条件不一致');
      await run(f=>{planFixture[f]=false;},fault);
    }
    await press('生成计划草稿');
    await waitText(root,'发版清单 · 已选 '+order.length+' 项');
    const req=await evaluate('planFixture.templates.at(-1)');
    assert.deepEqual(req.checks,order);
    assert.equal(req.chip,'K1');
    assert.equal(req.desktop_transport,'usb');
    await expectPreview({session_handoff:suite==='login'?'logout':'verify-empty'});
    await expectPreview({project:'K1'});
    await expectPreview({device_code:'example:4'});
    await expectPreview({visual_sha256:'d'.repeat(64)});
    await expectPreview(null,'K1 · example:3 · '+order.at(-1));
  }
  for (const input of [null,false,'true']) {
    await run(value=>{planFixture.pinyin=true;planFixture.input=value;},input);
    await openRelease('check');
    assert.equal(await hasChoice('TX-4990'),false);
    await fieldValue('芯片与板载存储','K3');
    assert.equal(await hasChoice('TX-4990'),false);
    await fieldValue('芯片与板载存储','K1');
    await press('关闭');
  }
  await evaluate('planFixture.input=true');
  await openRelease('check');
  await fieldValue('检查范围','TX-4990');
  await waitText(root,'10 步拼音检查');
  for (const bad of [{projects_explicit:false},{project:'K3',projects:[{code:'K3'}]},{projects:[{code:'K1'},{code:'K3'}]},
    {desktop_usb_available:false},{visual_sha256:'1'.repeat(64)},{steps:[]}]){
    await run(o=>{planFixture.changedPinyin=o;},bad);
    await press('生成计划草稿');
    await waitText(root,'请核对拼音专项的原用例');
  }
  await evaluate('planFixture.changedPinyin=null');
  await fieldValue('系统来源','previous');
  await press('生成计划草稿');
  await waitText(root,'系统检查和清单外拼音专项');
  const check=await evaluate('planFixture.templates.at(-1)');
  assert.equal(check.suite,'check');
  assert.equal(check.checks,undefined);
  assert.equal(check.desktop_transport,undefined);
  // A capability can disappear between composing and reviewing a plan.
  for (const flag of ['pinyin','input']) {
    await run(key=>{planFixture[key]=false;},flag);
    await press('核对计划');
    await waitText(root,'当前工位无法核验拼音输入');
    await press('返回编辑');
    await run(key=>{planFixture[key]=true;},flag);
  }
  await expectPreview({device_code:'example:4'});
  await expectPreview({chip:'K3'});
  await expectPreview({project:'K3'});
  await expectPreview({release_check:'TX-4990'});
  await expectPreview(null,'K1 · example:3');
  const pinyinSteps=await evaluate('planFixture.visualPlan.steps');
  assert.deepEqual(pinyinSteps.map(s=>s.kind),['check','shell','visual','shell']);
  assert.deepEqual(pinyinSteps[1],pinyinSteps[3]);
  assert.equal(pinyinSteps[2].case_id,'TX-4990');
  assert.equal(pinyinSteps[2].desktop_transport,'usb');
  await size(390);await snapshot('k1-pinyin-mobile');await size(1480);
  await evaluate('planFixture.noImage=true');
  // No matching receipt. Reopening a draft without template
  // metadata must still reject a mismatched visual handoff.
  await openRelease('check');
  await fieldValue('系统来源','previous');
  await fieldValue('检查范围','TX-4990');
  await press('生成计划草稿');
  await waitText(root,'系统检查和清单外拼音专项');
  await waitText(root,'没有可关联的刷机记录');
  await press('保存草稿');
  await press('＋ 新建计划');
  await click(root+' .plan-item');
  await expectPreview({session_handoff:'lock'});
  await expectPreview({project:'K3'});
  await expectPreview({release_check:'TX-4990'});
  await expectPreview(null,'K1 · example:3');
  assert.deepEqual(await evaluate('planFixture.visualPlan.steps.map(s=>s.kind)'),['check','visual']);
  await press('删除当前草稿');
  await evaluate("Object.assign(planFixture,{changedPinyin:null,groupProject:'Debian',login:true})");
  await openRelease('login');
  await fieldValue('检查范围','login-all');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 4 项');
  await expectPreview({device_code:'example:4'});
  await expectPreview({chip:'K3'});
  await expectPreview(null,'K1 · example:3');
  await evaluate('Object.assign(planFixture,{groupProject:null,oldTemplate:true})');
  // Legacy login references still work in their original project.
  await press('＋ 新建计划');
  await selectDemo('DEMO-002');
  await openRelease('login');
  await fieldValue('芯片与板载存储','K3');
  await fieldValue('检查范围','GUI-25');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  assert.deepEqual(await evaluate('planFixture.templates.at(-1).checks'),['GUI-25']);
  assert.equal(await evaluate('planFixture.templates.at(-1).auto_image'),undefined);
  await expectPreview(null,'所属项目 K3');
  await evaluate("planFixture.groupProject='Debian'");
  await openRelease('login');
  await fieldValue('检查范围','GUI-25');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  await expectPreview({project:'K3'});
  await expectPreview({chip:null});
  await expectPreview({device_code:''});
  await expectPreview(null,'所属项目 Debian');
  await evaluate("planFixture.groupProject=null");
  // The same project may own both chip families. A reloaded legacy
  // preview cannot stand in for the selected Debian project.
  // The K1 sharing flag is not required on a K3.
  await evaluate("Object.assign(planFixture,{pinyin:false,pinyinSerial:'DEMO-002'})");
  await openRelease('check');
  await fieldValue('检查范围','TX-4990');
  await press('生成计划草稿');
  await waitText(root,'系统检查和清单外拼音专项');
  assert.ok(await evaluate("document.querySelector('#case-plan-editor .plan-step-config').textContent.includes('K3 · example:2 · Debian · TX-4990')"));
  await expectPreview({project:'K3'});
  await expectPreview({chip:'K1'});
  await expectPreview({device_code:'example:3'});
  await expectPreview({chip:null,device_code:null});
  await expectPreview({project:'K1'});
  await expectPreview({personal:false});
  await expectPreview({case_id:'TX-4931',code:'OS_DEBIAN_FCITX_0001',visual_sha256:'500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a'});
  await expectPreview(null,'所属项目 Debian');
  assert.deepEqual(await evaluate('planFixture.visualPlan.steps.map(s=>s.kind)'),['check','visual']);
  // A hand-written K3 step can omit case_code. Keep the exact draft,
  // require current support and compare the resolved preview code.
  const manual=await evaluate('planFixture.visualPlan');
  const manualStep=manual.steps.at(-1);
  delete manualStep.case_code;
  await press('计划 JSON');
  await change(root+' textarea',JSON.stringify(manual));
  await press('导入为草稿');
  for (const input of [null,'true',false]) {
    await run(v=>{planFixture.input=v;},input);
    await press('核对计划');
    await waitText(root,'当前工位无法核验拼音输入');
    await press('返回编辑');
  }
  await evaluate('planFixture.input=true');
  for (const bad of [{code:null},{code:'OTHER'},{case_id:'TX-1'},{visual_sha256:'1'.repeat(64)}])
    await expectPreview(bad);
  await expectPreview(null,'所属项目 Debian');
  assert.deepEqual(await evaluate('planFixture.visualPlan'),manual);
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),manual);
  await selectDemo('DEMO-001');
  await expectPreview({chip:'K1',release_check:'TX-4990',device_code:'example:3'});
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await evaluate('planFixture.autoLogin=true');
  await press('＋ 新建计划');
  await press('＋ 添加步骤');
  await waitText(root,'检查应用窗口与标题');
  await fieldValue('DeckLab AI','window');
  await waitText(root,'通过 USB 自动登录 bianbu');
  await snapshot('fresh-user');
  for (const stage of ['login-desktop','desktop']) {
    if (stage==='desktop') {
      await press('配置');
      await fieldValue('桌面阶段','desktop');
    }
    await press('完成');
    await press('计划 JSON');
    const added=await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value).steps");
    assert.deepEqual(added,[{kind:'visual',case_id:'window',stage,catalogue_revision:'c'.repeat(64),
      ...(stage==='login-desktop' && {desktop_transport:'usb'})}]);
    await press('计划 JSON');
  }
  await evaluate('planFixture.autoLogin=false');
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await press('＋ 新建计划');
  await selectDemo('DEMO-002');
  await click('.plan-board:nth-last-of-type(1) input');
  await press('＋ 添加步骤');
  await waitText(root,'启动应用并核对进程');
  await change('.plan-step-config select','shell-'+'b'.repeat(24));
  await waitText(root,'按命令选路');
  await press('完成');
  await press('计划 JSON');
  const shell=await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value).steps[0]");
  assert.deepEqual(shell,{kind:'shell',case_id:'shell-'+'b'.repeat(24),case_revision:3});
  const testPlan={name:'桌面版安装与升级回归',steps:[
    {kind:'flash',artifact_id:'a'.repeat(24),target_storage:'mmc:2',verify:'required',skip_ec:true},
    {kind:'check',systems:['debian','bianbu'],retries:3,wait_seconds:90},
    {...shell,channels:['adb','serial','ssh'],retries:1},
    {kind:'visual',case_id:'TX-22',case_code:'CASE-22',catalogue_revision:'c'.repeat(64),stage:'team-setup',
      visual_sha256:'f'.repeat(64),desktop_transport:'usb'},
    {kind:'visual',case_id:'TX-23',case_code:'CASE-23',catalogue_revision:'c'.repeat(64),stage:'team-login',
      visual_sha256:'e'.repeat(64),desktop_transport:'usb'},
    {kind:'visual',case_id:'TX-24',case_code:'CASE-24',catalogue_revision:'c'.repeat(64),stage:'team-login-desktop',
      visual_sha256:'a'.repeat(64),desktop_transport:'usb'},
    {kind:'titanx',case_id:'44',case_code:'CASE-44',project:'Demo',script_sha256:'d'.repeat(64),rounds:500},
  ]};
  const load=async p=>{
    await change(root+' textarea',JSON.stringify(p));
    await press('导入为草稿');
  };
  const batch={name:'同板脚本',steps:[1,2].map(n=>({kind:'titanx',case_id:String(n),
    case_code:'sample_'+n,project:'Demo',board_script_sha256:String(n).repeat(64),rounds:1}))};
  for(const group of [[],null,[[1,1]],[[2,1]],[[1,3]],[[1,2],[1,2]]]){
    await load({...batch,team_batches:group});
    await waitText(root,'请检查合批步骤');
  }
  await load(batch);
  await click('.plan-row:nth-child(3) .plan-actions button:nth-child(3)');
  await press('与上一步合批');
  await waitText(root,'共用一个 TitanX 计划');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),
    {...batch,team_batches:[[1,2]]});
  if (!await evaluate("document.querySelectorAll('.plan-board input:checked').length")) await click('.plan-board input');
  for(const mode of ['legacy','device','hash','ok']){
    await run(v=>{planFixture.staleBatch=v;},mode);
    await press('核对计划');
    await waitText(root,mode==='ok'?'第 2 项 · pc-example:1':'合批步骤、设备或项目不匹配');
    assert.deepEqual(await evaluate('planFixture.start'),[]);
    if(mode==='ok') await snapshot('batch-preview');
    await press('返回编辑');
  }
  await run(()=>document.querySelectorAll('.plan-board input:checked').forEach(b=>b.click()));
  await click('.plan-row:nth-child(3) .plan-actions button:nth-child(3)');
  await press('拆分批次');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),batch);
  const example=require('../examples/release-selftest.json');
  await load(example);
  await waitText(root,'执行顺序 · 16 步');
  await waitText(root,'每板刷写 2 次');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),example);
  assert.deepEqual(await evaluate('planFixture.previews'),[]);
  await load({...testPlan,command:'unsupported'});
  await waitText(root,'仅支持用例和镜像引用');
  await load({...testPlan,steps:[{...shell,channels:['adb','adb']}]});
  await waitText(root,'仅支持用例和镜像引用');
  await load({...testPlan,steps:[{...testPlan.steps[0],skip_ec:'true'}]});
  await waitText(root,'仅支持用例和镜像引用');
  for (const change of [{stage:'team-desktop'},{desktop_transport:'network'},{desktop_transport:null}]) {
    await load({...testPlan,steps:[{...testPlan.steps[3],...change}]});
    await waitText(root,'仅支持用例和镜像引用');
  }
  await load(testPlan);
  await waitText(root,'仅 USB');
  await waitText(root,'mmc:2');
  await waitText(root,'保留 EC');
  await press('通路策略');
  await waitText(root,'各步不同');
  const choices=await evaluate("[...document.querySelectorAll('#case-plan-editor .plan-step-config select option')].map(x=>x.value)");
  assert.equal(new Set(choices.filter(Boolean)).size,15);
  assert.ok(choices.includes('ssh,serial') && choices.includes('serial,ssh,adb'));
  await press('完成');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),testPlan);
  await load(testPlan);
  await click('.plan-row:nth-child(3) .plan-actions button:nth-child(2)');
  await click('.plan-row:nth-child(4) .plan-actions button:nth-child(1)');
  await press('保存草稿');
  await press('删除当前草稿');
  await waitText(root,'草稿已删除');
  await press('保存草稿');
  await click('.plan-board input');
  await click('.plan-board:nth-last-of-type(1) input');
  assert.equal(await evaluate("document.querySelectorAll('.plan-board input:checked').length"),2);
  await snapshot('desktop');
  await size(390);await snapshot('mobile');await size(1480);
  for (const mismatch of ['ec','code','usb','missing','logout','extra','inactive','invalidFlag','wrongHash','wrongTarget']) {
    await evaluate('planFixture.mismatch='+JSON.stringify(mismatch));
    await press('核对计划');
    await waitText(root,'与计划不一致');
    assert.ok(await evaluate("document.querySelector('.plan-footer .pri').disabled && !document.querySelector('.plan-footer input')"));
    assert.deepEqual(await evaluate('planFixture.start'),[]);
    await press('返回编辑');
  }
  await evaluate('delete planFixture.mismatch');
  await press('核对计划');
  await waitText(root,'可提交');
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  assert.ok(await evaluate("document.querySelector('.plan-footer .pri').disabled"));
  await waitText(root,'锁定本计划的专用会话');
  await waitText(root,'仅限 Debian GNOME');
  await waitText(root,'连续登录开始前须退出已有图形用户会话');
  await snapshot('review');
  await size(390);await snapshot('mobile-review');await size(1480);
  await click('.plan-footer input');
  await press('开始执行');
  await waitText(report,'通路不可用');
  await waitText(report,'ADB → 串口');
  await waitText(report,'设备目录已恢复，板卡和授权核对通过');
  await waitText(report,'目录复查 1 次');
  const sent=await evaluate('planFixture.start');
  assert.equal(sent.length,2);
  assert.notEqual(sent[0].request_id,sent[1].request_id);
  for (const row of sent) {
    assert.equal(row.review,'review-'+row.serial);assert.ok(row.confirm_flash);
    assert.deepEqual(row.plan,testPlan);
  }
  assert.ok((await evaluate('planFixture.queries')).some(q=>q.request_id===sent[0].request_id));
  await waitText(report+' .plan-item:last-child','执行中 3 / 7');
  assert.equal((await evaluate('planFixture.queries')).filter(q=>q.id==='2'.repeat(24) || q.request_id===sent[1].request_id).length,0);
  await snapshot('attempts');
  await press('停止后续步骤',report);
  await until(()=>evaluate('planFixture.tasks[0].cancel_requested'),'cancel');
  await waitText(report,'只复制未执行步骤');
  const archive=await evaluate('planFixture.tasks');
  assert.ok(!archive[1].cancel_requested);
  assert.deepEqual(await evaluate('planFixture.unexpected'),[]);
  await rpc('Page.reload');
  await until(()=>evaluate('typeof planFixture==="undefined" && document.querySelector("#b-station-cases")?.checkVisibility()'),'restored app');
  await run(fixture,archive);
  await open();
  await press('查看上次提交 · 2 块板');
  await waitText(report,'通路不可用');
  await run(()=>{planFixture.stale=true;});
  await click('#case-plan-report .plan-item:last-child');
  await waitText(report,'与原板卡、连接或请求不符');
  await run(()=>{planFixture.stale=false;});
  await press('刷新',report);
  await waitText(report,'停止后续步骤');
  await size(390);await snapshot('mobile-report');
  await evaluate("planFixture.imageParent='confirmed'");
  await press('刷新',report);
  await waitText(report,'保留镜像核对，复制未执行步骤');
  await waitText(report,'启动盘类型一致');
  await click(report+' .plan-image-receipt summary');
  await waitText(report,'刷机任务 '+'3'.repeat(24));
  await snapshot('mobile-image-receipt');
  await evaluate("planFixture.imageParent='old'");
  await press('刷新',report);
  await waitText(report,'未能确认原步骤关联的镜像记录');
  assert.equal(await evaluate("!!document.querySelector('#case-plan-report .plan-image-receipt')"),false);
  await evaluate('delete planFixture.imageParent');
  await evaluate("planFixture.afterParent='confirmed'");
  await press('刷新',report);
  await waitText(report,'复制整份计划会保留刷机步骤');
  await run(r=>{document.querySelectorAll(r+' .plan-evidence')[1].open=true;},report);
  await waitText(report,'启动盘类型一致');
  assert(!await evaluate("document.querySelector('#case-plan-report').innerText.includes('复制未执行步骤')"));
  await click(report+' .plan-image-receipt summary');
  await waitText(report,'刷机任务 '+'3'.repeat(24));
  await snapshot('mobile-after-flash-receipt');
  await evaluate("planFixture.afterParent='stale'");
  await press('刷新',report);
  await until(()=>evaluate("!document.querySelector('#case-plan-report .plan-image-receipt')"),'stale write receipt');
  await run(r=>{document.querySelectorAll(r+' .plan-evidence')[1].open=true;},report);
  await waitText(report,'未能确认原步骤关联的镜像记录');
  assert.equal(await evaluate("!!document.querySelector('#case-plan-report .plan-image-receipt')"),false);
  await evaluate("planFixture.afterParent='wrong-fw'");
  await press('刷新',report);
  await waitText(report,'固件变更后取消');
  await run(r=>{document.querySelectorAll(r+' .plan-evidence')[1].open=true;},report);
  await waitText(report,'未能确认原步骤关联的镜像记录');
  assert.equal(await evaluate("!!document.querySelector('#case-plan-report .plan-image-receipt')"),false);
  await evaluate('delete planFixture.afterParent');
  // Reopening the original task must not use current capabilities, infer a
  // missing code or label a different step's input as confirmed.
  const receipts=[{}, {case_code:null}, {case_code:'OTHER'}, {step:2}, {case_id:'TX-1'},
    {visual_sha256:'2'.repeat(64)}, {state:'failed'}, {chip:'K1',release_check:'TX-4990'}, {pinyin_input_confirmed:'true'}];
  for (const [index,override] of receipts.entries()) {
    const marker='历史回执 '+index;
    await run(o=>{planFixture.pinyinParent=o;},{step:manualStep,marker,override});
    await press('刷新',report);
    await waitText(report,marker);
    await waitText(report,index?'拼音输入未确认':'拼音输入已确认');
  }
  await evaluate('delete planFixture.pinyinParent');
  await press('刷新',report);
  await waitText(report,'停止后续步骤');
  await click('#case-return-records');
  await waitText('#case-record-list',testPlan.name);
  // Active records sort first. Open the completed cancellation from history.
  await click('#case-record-list li:last-child button');
  await press('查看执行详情','#case-record-detail');
  await waitText(report,'通路不可用');
  await waitText(report,'只复制未执行步骤');
  await waitText(report,'目录复查 1 次');
  await press('只复制未执行步骤',report);
  await waitText(root,'执行顺序 · 4 步');
  await press('计划 JSON');
  const remaining=await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)");
  assert.deepEqual(remaining.steps,testPlan.steps.slice(3));
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await size(1480);
  await click('#board-tests-catalogue-tab');
  await click('#board-tests-local-tab');
  await until(()=>evaluate('document.querySelector("#board-tests-new-case")?.disabled===false'),'mixed library');
  await click('#board-tests-new-case');
  await snapshot('new-case');
  await click('#case-start-mixed');
  await waitText(root,'启动应用并核对进程');
  await change(root+' input.plan-name','应用启动与桌面检查');
  assert.equal(await evaluate("document.querySelector('#board-tests-catalogue-tab').getAttribute('aria-pressed')"),'true');
  await fieldValue('上位机或板端脚本',shell.case_id);
  await waitText(root,'按命令选路');
  assert.ok(await evaluate("document.querySelector('#case-plan-editor .plan-footer .pri').disabled"));
  await press('完成');
  await press('＋ 添加步骤');
  await waitText(root,'检查应用窗口与标题');
  await fieldValue('DeckLab AI','window');
  await press('完成');
  await snapshot('mixed');
  await press('保存混合用例');
  await waitText('#case-catalogue','编辑混合用例');
  assert.equal(await evaluate('planFixture.saves.length'),1,'lost save response must not replay');
  await press('编辑混合用例','#case-catalogue');
  await waitText(root,'执行顺序 · 2 步');
  await change(root+' input.plan-name','应用启动与桌面检查（修订）');
  await press('保存混合用例');
  await waitText('#case-catalogue','编辑混合用例');
  const saved=await evaluate('planFixture.saves');
  assert.equal(saved.length,2);
  assert.equal(saved[1].revision,1);
  assert.deepEqual(saved[1].steps,[shell,{kind:'visual',case_id:'window',stage:'desktop',catalogue_revision:'c'.repeat(64)}]);
  await click('#case-plan-tab');
  await waitText(root,'执行顺序 · 4 步');
  await press('＋ 新建计划');
  await click('#board-tests-catalogue-tab');
  await waitText('#case-catalogue','编辑混合用例');
  await click('#case-local-add-step');
  await waitText(root,'执行顺序 · 1 步');
  if (!await evaluate("document.querySelector('.plan-board input:checked')")) await click('.plan-board input');
  await evaluate('planFixture.staleMixed=true');
  await press('核对计划');
  await waitText(root,'混合用例预检与保存的版本或顺序不符');
  await press('返回编辑');
  await evaluate('planFixture.staleMixed=false;planFixture.replacedMixed=true');
  await press('核对计划');
  await waitText(root,'混合用例预检与保存的版本或顺序不符');
  await press('返回编辑');
  await evaluate('planFixture.replacedMixed=false');
  await press('核对计划');
  await waitText(root,'可提交');
  await waitText(root,'版本 2 · 第 2 步');
  await press('返回编辑');
  await press('计划 JSON');
  const temporary_upload={request_id:'7'.repeat(32),sha256:'a'.repeat(64),size:2048,boot_id:'11111111-1111-4111-8111-111111111111'};
  const bound={name:'使用已核验的工具',steps:[{...shell,channels:['adb']},
    {kind:'titanx',case_id:'25',case_code:'CASE-25',project:'Demo',rounds:1,board_script_sha256:'1'.repeat(64),temporary_upload},
    {...shell,channels:['adb'],case_id:'shell-'+'d'.repeat(24)}]};
  await load(bound);
  await waitText(root,'执行顺序 · 3 步');
  if (!await evaluate("document.querySelector('.plan-board input:checked')")) await click('.plan-board input');
  await evaluate('planFixture.staleUpload=true');
  await press('核对计划');
  await waitText(root,'清理范围与计划不一致');
  await press('返回编辑');
  await evaluate('planFixture.staleUpload=false');
  await press('核对计划');
  await waitText(root,'同意失败或取消后的清理');
  await waitText(root,temporary_upload.boot_id);
  await waitText(root,'清理临时文件');
  await waitText(root,'可提交');
  await snapshot('temporary');
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  assert.deepEqual(await evaluate('planFixture.unexpected'),[]);
  return {imageLink:true,imageReview:true,imageHistory:true,afterFlash:true,otaDraft:true,afterFlashHistory:true,
    optionalPinyinCode:true,pinyinReport:true,mixedSaveRecovery:true,releaseTemplate:true,unstartedStepsOnly:true,
    planEditor:true,independentBoards:2,explicitFlash:true,lookupAfterDisconnect:true,reload:true};
};
