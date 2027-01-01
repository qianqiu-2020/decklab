'use strict';

// The simulated IDs and digests are deliberately independent of a team's catalogue.
const assert = require('node:assert/strict');
const path = require('node:path');
const vm = require('node:vm');
const {buildSync} = require('../frontend/node_modules/esbuild');
const {outputFiles} = buildSync({
  entryPoints:[path.join(__dirname,'../frontend/src/browser-modules/board-tests/release-template.ts')],
  bundle:true, format:'iife', globalName:'release', write:false,
});
const {releaseSuites, releaseRequest, checkedTemplate, confirmedVisual} =
  vm.runInNewContext(outputFiles[0].text+';release',{window:{preact:require('../frontend/node_modules/preact')}});
const workflows={
  'desktop-basics':['GUI-04','GUI-07','GUI-14'],
  'applications':['GUI-29','GUI-30','GUI-40','GUI-41'],
  'appearance':['GUI-31','GUI-32','GUI-33'],
  'sound':['GUI-34','GUI-35','GUI-36','GUI-37','GUI-38'],
  'video-site':['GUI-39'],
  'upgrade-desktop':['GUI-40','GUI-41','GUI-06','GUI-15'],
};
const probes=['codium','keyboard','wallpaper','image','solid','mute','volume','balance','music','mpv','firefox','writer','about'];
const catalogue={
  revision:'a'.repeat(64),desktop_checks_supported:true,desktop_workflows:workflows,
  desktop_usb_supported:true,session_handoff_supported:true,test_user:'sample',video_site_available:true,
};
const board={key:'sample',serial:'test-001',connection_id:'b'.repeat(24)};
const legacy=releaseSuites().map(([id])=>id);
const enabled=releaseSuites(catalogue).map(([id])=>id);
assert(legacy.includes('local-desktop') && !enabled.includes('local-desktop'));
const form={chip:'K3',rounds:500,suite:'video-site',check:'',verify:'',usb:false};
for(const field of ['desktop_usb_supported','session_handoff_supported','desktop_checks_supported','video_site_available','test_user']){
  assert.throws(()=>releaseRequest(form,[],{...catalogue,[field]:undefined}));
}
assert.throws(()=>releaseRequest({...form,suite:'upgrade-desktop',check:'GUI-40'},[],catalogue));
assert.throws(()=>releaseRequest({...form,suite:'applications',check:'GUI-39'},[],catalogue));
for(const chip of ['K1','K3']){
  for(const [suite,ids] of Object.entries(workflows)){
    assert(enabled.includes(suite) && !legacy.includes(suite));
    const args=releaseRequest({...form,chip,suite},[],catalogue);
    assert.equal(args.desktop_transport,'usb');
    const selected=ids.map((id,i)=>({id,step:i+2,title:id,project:'Debian',desktop_probe:probes[Number(id.slice(4))-29]}));
    const steps=[{kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180},
      ...ids.map((id,i)=>({kind:'visual',stage:'team-login-desktop',desktop_transport:'usb',
        case_id:'TX-'+(101+i),case_code:'DEMO_'+(101+i),visual_sha256:'e'.repeat(64),catalogue_revision:catalogue.revision}))];
    const response={...board,template_id:'debian-release',chip,suite,plan:{name:'Example',steps},
      coverage:{catalogue_count:selected.length,verify_case:false,selected,excluded:{}}};
    const draft=checkedTemplate(response,board,args,selected,catalogue);
    const preview={...board,steps:steps.map((s,i)=>i?{...s,code:s.case_code,desktop_probe:selected[i-1].desktop_probe,
      desktop_profile:['GUI-06','GUI-15'].includes(ids[i-1])?undefined:ids[i-1],
      project:'Debian',chip,target:'desktop',execution_mode:'ai_visual',device_code:'TEST',personal:true,
      required_system:'debian',required_desktop:'gnome'}:s)};
    assert(confirmedVisual(response,draft,preview,catalogue),suite);
    assert(confirmedVisual(undefined,draft,preview,catalogue),suite+' reopened');
    assert(!confirmedVisual(response,draft,preview,{...catalogue,desktop_checks_supported:false}));
    assert(!confirmedVisual(response,draft,{...board,steps:preview.steps.slice(0,-1)},catalogue));
    for(const change of [{chip:chip==='K1'?'K3':'K1'},{desktop_transport:'network'},{desktop_profile:undefined},
      {desktop_probe:'unrecognized'},{device_code:''},{personal:false},{project:chip},{visual_sha256:'f'.repeat(64)}]){
      const changed=preview.steps.map((step,i)=>i===1?{...step,...change}:step);
      assert(!confirmedVisual(response,draft,{...board,steps:changed},catalogue),suite+' '+Object.keys(change)[0]);
    }
    if(ids.length>1){
      const reversed={...response,coverage:{...response.coverage,selected:[...selected].reverse()}};
      assert.throws(()=>checkedTemplate(reversed,board,args,selected,catalogue));
    }
  }
}
console.log('ok - paired desktop templates require installed workflows, exact order, personal board and USB readback');
