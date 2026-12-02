// Owner-only host file inspection. Edited bytes become a new reviewed image.
(function(global){
  'use strict';
  function create(options){
    var $=options.byId,client=global.DeckLabTasks.createClient(options.fetch),artifact=null,choose=null,member='',revision='',generation=0,busy=false,activeTask=null,pendingEdit=null,pendingImport=null,archiveOnly=false;
    var phases={'copying-image-directory':'创建可编辑副本','importing-image':'正在导入镜像包'};
    var codeEditor = null, editorLoad = null, reading = false;
    function status(value){$('iw-status').textContent=value;}
    function controls(){
      ['iw-import','iw-refresh','iw-replace','iw-fork','iw-browse'].forEach(function(id){$(id).disabled=busy;});
      $('iw-save').disabled=busy||reading||!member;
      $('iw-directory').disabled=busy;
      $('iw-close').disabled=busy;
      ['iw-files','iw-directories'].forEach(function(id){
        $(id).querySelectorAll('button').forEach(function(node){node.disabled=busy||node.dataset.atRoot==='true';});
      });
      if(codeEditor)codeEditor.setReadOnly(busy||reading);
    }
    function editor(){
      if(!editorLoad){
        function script(name){
          return new Promise(function(resolve,reject){
            var node=document.createElement('script');node.src='/vendor/ace/'+name;
            node.onload=resolve;node.onerror=reject;document.head.appendChild(node);
          });
        }
        editorLoad=script('ace.js').then(function(){
          return Promise.all(['mode-json.js','mode-yaml.js','theme-github.js','theme-tomorrow_night.js'].map(script));
        }).then(function(){
          codeEditor=global.ace.edit($('iw-code'),{fontSize:13,showPrintMargin:false,tabSize:2,
            useWorker:false,wrap:true});
          codeEditor.textInput.getElement().setAttribute('aria-label',
            global.DeckLabI18n ? global.DeckLabI18n.translate('文件内容') : '文件内容');
          codeEditor.session.on('change',function(){$('iw-text').value=codeEditor.getValue();});
          return codeEditor;
        }).catch(function(){return null;});
      }
      return editorLoad;
    }
    function fileRows(files){
      var list=$('iw-files'), folders=new Map();
      list.textContent='';
      files.forEach(function(file){
        var parts=file.name.split('/'), name=parts.pop(), directory=parts.join('/'), group=list;
        if(directory){
          if(!folders.has(directory)){
            var section=document.createElement('details');section.className='iw-folder';section.open=true;
            var label=document.createElement('summary');label.textContent=directory+'/';label.dataset.i18nIgnore='';
            section.appendChild(label);list.appendChild(section);folders.set(directory,section);
          }
          group=folders.get(directory);
        }
        var button=document.createElement('button');button.type='button';button.className='iw-file-row';
        button.title=file.name;button.dataset.i18nIgnore='';button.setAttribute('aria-pressed','false');
        var basename=document.createElement('span');basename.textContent=name;button.appendChild(basename);
        var size=document.createElement('small');size.textContent=options.formatBytes(file.size);button.appendChild(size);
        button.addEventListener('click',function(){select(file,button);});group.appendChild(button);
      });
    }
    function resetPreview(){
      $('iw-editor').hidden=true;$('iw-placeholder').hidden=false;member='';reading=false;
    }
    function payload(action){return {action:action,id:artifact&&artifact.id,path:member,revision:revision};}
    function renderDirectories(result){
      var box=$('iw-directories');box.textContent='';box.hidden=false;
      var head=document.createElement('div');head.className='iw-directory-head';
      var up=document.createElement('button');up.type='button';up.textContent='↑ 上一级';
      up.disabled=result.parent===result.directory;
      up.dataset.atRoot=String(up.disabled);
      up.addEventListener('click',function(){$('iw-directory').value=result.parent;browse();});
      var location=document.createElement('span');location.textContent=result.directory;
      location.title=result.directory;location.dataset.i18nIgnore='';
      head.appendChild(up);head.appendChild(location);box.appendChild(head);
      if(!artifact&&!archiveOnly){
        var useFolder=document.createElement('button');useFolder.type='button';useFolder.className='pri iw-use-directory';
        useFolder.textContent='选择当前目录';
        useFolder.addEventListener('click',function(){importPath(result.directory);});
        head.appendChild(useFolder);
      }
      var list=document.createElement('div');list.className='iw-directory-list';box.appendChild(list);
      function row(item,folder){
        var entry=document.createElement('div');entry.className='iw-source-row';
        var button=document.createElement('button');button.type='button';
        button.className='iw-directory-row '+(folder?'iw-directory-folder':'iw-directory-archive');
        button.title=item.path;
        var name=document.createElement('span');name.textContent=item.name;name.dataset.i18nIgnore='';
        var detail=document.createElement('small');
        detail.textContent=folder?'›':Number.isFinite(item.size)?options.formatBytes(item.size):'';
        button.appendChild(name);button.appendChild(detail);
        button.addEventListener('click',function(){
          if(!folder){importPath(item.path);return;}
          $('iw-directory').value=item.path;browse();
        });
        entry.appendChild(button);
        if(folder&&!artifact&&!archiveOnly){
          var selectFolder=document.createElement('button');selectFolder.type='button';
          selectFolder.className='iw-source-action';
          selectFolder.textContent='选择目录';
          selectFolder.addEventListener('click',function(){importPath(item.path);});
          entry.appendChild(selectFolder);
        }else if(!folder){
          var selectFile=document.createElement('span');
          selectFile.className='iw-source-action';selectFile.textContent='选择文件';
          button.appendChild(selectFile);
        }
        list.appendChild(entry);
      }
      (result.directories||[]).forEach(function(item){row(item,true);});
      if(!artifact)(result.archives||[]).forEach(function(item){row(item,false);});
      (result.files||[]).forEach(function(item){
        var entry=document.createElement('div');entry.className='iw-directory-row iw-directory-file';
        var name=document.createElement('span');name.textContent=item.name;name.title=item.name;name.dataset.i18nIgnore='';
        var detail=document.createElement('small');detail.textContent=options.formatBytes(item.size);
        entry.appendChild(name);entry.appendChild(detail);list.appendChild(entry);
      });
      if(!list.children.length){
        var empty=document.createElement('p');empty.className='iw-placeholder';
        empty.textContent='此目录为空。';list.appendChild(empty);
      }
    }
    async function browse(){
      var seq=++generation,value=$('iw-directory').value.trim();
      status('正在读取目录…');
      try{
        var result=await client.request('/api/image-workspace',{action:'directories',directory:value});
        if(seq!==generation||!$('image-workspace-dialog').open||$('iw-directory').value.trim()!==value)return;
        $('iw-directory').value=result.directory;renderDirectories(result);status('');
      }catch(error){if(seq===generation&&$('iw-directory').value.trim()===value)status(error.message);}
    }
    async function load(){
      if(!artifact)return;var seq=++generation;busy=true;controls();
      try{
        var result=await client.request('/api/image-workspace',payload('list'));
        if(seq!==generation)return;
        revision=result.revision;$('iw-directory').value=result.directory;
        $('iw-image-name').textContent=artifact.name || '';resetPreview();
        fileRows(result.files || []);
        status(result.editable?'修改后请重新读取此目录，生成新的镜像预览。':'覆盖文件会创建可编辑副本，保留原镜像缓存。');
      }catch(error){status(error.message);}finally{if(seq===generation){busy=false;controls();}}
    }
    async function select(file, button){
      member=file.name;$('iw-editor').hidden=false;$('iw-placeholder').hidden=true;
      $('iw-files').querySelectorAll('button[aria-pressed="true"]').forEach(function(node){node.setAttribute('aria-pressed','false');});
      button.setAttribute('aria-pressed','true');
      $('iw-name').textContent=file.name;$('iw-meta').textContent=options.formatBytes(file.size);$('iw-text').value='';
      var ext=(file.name.split('.').pop() || '').toLowerCase();
      var textual=['json','yaml','yml','txt','cfg','conf','md'].includes(ext);
      $('iw-code').hidden=$('iw-text').hidden=true;
      $('iw-binary').hidden=textual;$('iw-save').hidden=!textual;
      reading=textual;controls();
      if(!textual)return;
      var selected=member,seq=generation;
      try{
        var result=await client.request('/api/image-workspace',payload('read'));
        if(seq!==generation||selected!==member)return;
        $('iw-text').value=result.text;
        var native=await editor();
        if(seq!==generation||selected!==member)return;
        if(native){
          $('iw-code').hidden=false;
          native.setTheme('ace/theme/'+(global.matchMedia && global.matchMedia('(prefers-color-scheme: dark)').matches
            ? 'tomorrow_night' : 'github'));
          native.session.setMode('ace/mode/'+(ext==='json'?'json':ext==='yaml'||ext==='yml'?'yaml':'text'));
          native.setValue(result.text,-1);native.clearSelection();native.resize();
        }else $('iw-text').hidden=false;
      }catch(error){if(seq===generation&&selected===member){status(error.message);$('iw-save').hidden=true;}}
      finally{if(seq===generation&&selected===member){reading=false;controls();}}
    }
    async function use(result,keepOpen,waiting){
      if(result.task){status(waiting||'正在准备镜像目录…');activeTask=result.task;$('iw-cancel').hidden=false;try{result=await client.watch(result.task,{key:''},function(task){activeTask=task;var p=task.progress||{};status((phases[p.phase]||p.phase||waiting||'正在准备镜像目录…')+(p.total?' · '+options.formatBytes(p.done||0)+' / '+options.formatBytes(p.total):''));});}finally{activeTask=null;$('iw-cancel').hidden=true;}}
      if(!result.artifact)throw new Error('镜像尚未准备好');
      var next=Object.assign({},result.artifact,{preparation_task:result.preparation_task});
      if(choose)choose(next);
      artifact=next;if(keepOpen)await load();else $('image-workspace-dialog').close();
    }
    async function save(action,replacement){
      if(busy||!member||action==='save'&&reading)return;var seq=generation;busy=true;controls();
      try{var data=payload(action);if(action==='save')data.text=$('iw-text').value;else data.replacement_id=replacement;
        var signature=JSON.stringify(data);
        if(!pendingEdit||pendingEdit.signature!==signature)pendingEdit={signature:signature,id:'image-edit-'+Date.now().toString(36)+'-'+Math.random().toString(36).slice(2)};
        data.request_id=pendingEdit.id;
        var result=await client.request('/api/image-workspace',data);if(seq===generation){await use(result);pendingEdit=null;}
      }catch(error){if(error.permanent||error.result)pendingEdit=null;if(seq===generation)status(error.message);}finally{if(seq===generation){busy=false;controls();}}
    }
    $('iw-cancel').addEventListener('click',function(){if(activeTask)client.request('/api/task-cancel',{id:activeTask.id}).catch(function(error){status(error.message);});});
    $('iw-close').addEventListener('click',function(){if(!busy){++generation;$('image-workspace-dialog').close();}});
    $('iw-browse').addEventListener('click',browse);
    $('iw-directory').addEventListener('keydown',function(event){
      if(event.key!=='Enter'||event.isComposing||busy)return;
      event.preventDefault();
      var path=$('iw-directory').value.trim();
      if(!artifact&&/\.(tar\.gz|tgz|tar|zip)$/i.test(path))importPath(path);
      else browse();
    });
    $('iw-copy').addEventListener('click',function(){options.copyText($('iw-directory').value);});
    $('iw-refresh').addEventListener('click',load);
    async function importPath(path){
      if(busy)return;
      if(!path){status('请选择镜像包或输入控制机路径。');return;}
      var data={action:archiveOnly?'import-archive':'import',path:path};
      var signature=JSON.stringify(data);
      if(!pendingImport||pendingImport.signature!==signature)pendingImport={signature:signature,id:'image-import-'+Date.now().toString(36)+'-'+Math.random().toString(36).slice(2)};
      data.request_id=pendingImport.id;
      ++generation;
      busy=true;controls();status('正在导入镜像…');
      try{await use(await client.request('/api/image-workspace',data),false,'正在导入镜像…');pendingImport=null;}
      catch(error){if(error.permanent||error.result)pendingImport=null;status(error.message);}
      finally{busy=false;controls();}
    }
    $('iw-import').addEventListener('click',function(){importPath($('iw-directory').value.trim());});
    $('iw-fork').addEventListener('click',async function(){if(busy||!artifact)return;busy=true;controls();try{await use(await client.request('/api/image-workspace',{action:'fork',id:artifact.id}),true);}catch(error){status(error.message);}finally{busy=false;controls();}});
    $('image-workspace-dialog').addEventListener('cancel',function(event){if(busy)event.preventDefault();else ++generation;});
    $('iw-save').addEventListener('click',function(){save('save');});
    $('iw-replace').addEventListener('click',function(){if(!busy)$('iw-upload').click();});
    $('iw-upload').addEventListener('change',async function(){
      var file=$('iw-upload').files[0];if(!file||busy)return;var staged;
      busy=true;controls();
      try{
        staged=(await client.request('/api/image-workspace',{action:'stage',name:file.name,size:file.size})).artifact;
        for(var offset=0;offset<file.size;){var bytes=new Uint8Array(await file.slice(offset,offset+1024*1024).arrayBuffer()),raw='';for(var i=0;i<bytes.length;i++)raw+=String.fromCharCode(bytes[i]);
          await client.request('/api/artifact-append',{id:staged.id,offset:offset,data_b64:btoa(raw)});offset+=bytes.length;status('上传替换文件 · '+options.formatBytes(offset)+' / '+options.formatBytes(file.size));}
        await client.request('/api/artifact-seal',{id:staged.id});busy=false;await save('replace',staged.id);
      }catch(error){status(error.message);}finally{busy=false;$('iw-upload').value='';controls();}
    });
    return {open:function(selected,onChoose,settings){
      if(busy)return;
      artifact=selected;choose=onChoose;archiveOnly=!!(settings&&settings.archiveOnly);++generation;member='';
      $('iw-title').textContent=artifact?'镜像工作目录':'从控制机导入镜像';
      $('iw-directory').placeholder=archiveOnly?'镜像包的绝对路径':'镜像包或解压目录的绝对路径';
      $('iw-workspace').hidden=$('iw-fork').hidden=!artifact;
      $('iw-import').hidden=!!artifact;
      $('iw-import-hint').hidden=!!artifact||!archiveOnly;
      $('iw-location').open=!artifact;
      $('iw-image-name').textContent=artifact && artifact.name || '';
      $('iw-files').textContent='';$('iw-directories').textContent='';$('iw-directories').hidden=true;
      resetPreview();
      $('iw-directory').value='';status('');$('image-workspace-dialog').showModal();
      if(artifact)load();else browse();
    }};
  }
  global.DeckLabImageWorkspaces={create:create};
})(window);
