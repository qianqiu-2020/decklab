//go:build decklab_registry_slice

package stationvisual

// These fixed, bounded commands run on the Debian target, under the test
// user. No interpreter, model-provided scripts or shell access are needed
// on the station. Only inspect connected outputs. Capture no audio data.
const soundRead = `import json,re,subprocess as s,sys
i=int(re.match(r"id (\d+),",s.check_output(["wpctl","inspect","@DEFAULT_AUDIO_SINK@"],text=True).strip())[1])
d=json.loads(s.check_output(["pw-dump"]))
n={x["id"]:x["info"] for x in d if x["type"].endswith(":Node")}
z=n[i]
assert z["props"]["media.class"]=="Audio/Sink"
a=next(x for x in z["params"]["Props"] if "channelVolumes" in x)
links={x["info"]["output-node-id"] for x in d if x["type"].endswith(":Link") and x["info"]["state"]=="active" and x["info"]["input-node-id"]==i}
p=[n[j]["props"] for j in links if n[j]["state"]=="running" and n[j]["props"].get("media.class")=="Stream/Output/Audio"]
m=sum(any(str(b.get(k,"")).lower() in sys.argv[1:] for k in ("application.id","application.name","application.process.binary")) for b in p)
print(json.dumps(dict(sink=i,serial=z["props"]["object.serial"],mute=a["mute"],volume=a["channelVolumes"],channels=a["channelMap"],streams=len(p),matched=m)))`

const soundRestore = `import json,re,subprocess as s,sys
i,serial,muted,levels,orig=sys.argv[1:]
assert s.check_output(["wpctl","inspect","@DEFAULT_AUDIO_SINK@"],text=True).strip().startswith("id "+i+",")
d=json.loads(s.check_output(["pw-dump"]))
assert not any(x["type"].endswith(":Link") and x["info"]["state"]=="active" and x["info"]["input-node-id"]==int(i) for x in d)
n=next(x["info"] for x in d if x["id"]==int(i))
assert str(n["props"]["object.serial"])==serial and n["props"]["media.class"]=="Audio/Sink"
a=next(x for x in n["params"]["Props"] if "channelVolumes" in x)
assert a["channelMap"]==["FL","FR"] and a["channelVolumes"]==json.loads(levels) and a["mute"]==json.loads(muted)
s.check_call(["pw-cli","set-param",i,"Props","{ mute: false, channelVolumes: %s }"%orig],stdout=s.DEVNULL)
print("{}")`

const settingsRead = `import json,sys
from gi.repository import Gio
out={}
for key in sys.argv[1:]:
 schema,name=key.rsplit("/",1)
 s=Gio.Settings.new(schema)
 u=s.get_user_value(name)
 out[key]=[None if u is None else u.print_(True),s.get_value(name).unpack()]
if len(out)>1:
 out["dark"]=Gio.Settings.new("org.gnome.desktop.interface").get_string("color-scheme")=="prefer-dark"
print(json.dumps(out))`

const settingsRestore = `import sys,json
from gi.repository import Gio,GLib
schema,k=sys.argv[1].rsplit("/",1)
s=Gio.Settings.new(schema)
old,seen=json.loads(sys.argv[2])
u=s.get_user_value(k)
assert [None if u is None else u.print_(True),s.get_value(k).unpack()]==seen
if old is None:s.reset(k)
else:assert s.set_value(k,GLib.Variant.parse(s.get_value(k).get_type(),old,None,None))
Gio.Settings.sync()
print("{}")`

const newTextFile = `import tempfile,json,os
d=tempfile.mkdtemp(prefix="decklab-check-",dir="/tmp")
a=os.lstat(d)
print(json.dumps(dict(path=d+"/check.txt",identity=f"{a.st_dev}:{a.st_ino}")))`

// Never glob the user's files. Check the same private directory and inode
// again on removal. A missing/extra/linked/replaced file must not authorize
// deleting a different file or removing a directory recursively.
const textFile = `import os,sys,stat,json,pathlib
p=pathlib.Path(sys.argv[1])
d=os.open(p.parent,os.O_DIRECTORY|os.O_NOFOLLOW)
a=os.fstat(d)
assert a.st_uid==os.getuid() and a.st_mode&511==448 and f"{a.st_dev}:{a.st_ino}"==sys.argv[2]
sig="none"
ok=False
try:f=os.open(p.name,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=d)
except FileNotFoundError:pass
else:
 b=os.fstat(f)
 assert stat.S_ISREG(b.st_mode) and b.st_nlink==1 and b.st_size<=128 and b.st_uid==os.getuid()
 sig=f"{b.st_dev}:{b.st_ino}:{b.st_ctime_ns}"
 ok=os.read(f,129).decode("utf-8-sig").rstrip("\r\n")==sys.argv[3]
if len(sys.argv)>4:
 assert sig==sys.argv[4] and os.path.samestat(a,p.parent.lstat())
 if sig!="none":
  assert os.path.samestat(b,os.stat(p.name,dir_fd=d,follow_symlinks=False))
  os.unlink(p.name,dir_fd=d)
 assert os.path.samestat(a,p.parent.lstat())
 p.parent.rmdir()
print(json.dumps(dict(matches=ok,signature=sig)))`

const pictureTools = `import os,sys,json,pathlib,urllib.parse as u,hashlib
b=pathlib.Path(os.getenv("XDG_DATA_HOME",pathlib.Path.home()/".local/share"))/"backgrounds"
def matches(p):
 return p.resolve()==p and p.is_file() and p.stat().st_size<=1048576 and hashlib.sha256(p.read_bytes()).hexdigest()==sys.argv[1]
def identity(p):
 a=p.stat()
 return f"{a.st_dev}:{a.st_ino}:{a.st_ctime_ns}"
`

const pictureList = pictureTools + `print(json.dumps(dict(files=sorted(identity(p) for p in b.iterdir() if matches(p)) if b.exists() else [])))`

const pictureCheck = pictureTools + `a=u.urlsplit(sys.argv[2])
p=pathlib.Path(u.unquote(a.path))
ok=a.scheme=="file" and not a.netloc and p.is_absolute() and matches(p)
sig=identity(p) if ok and b==p.parent else ""
if len(sys.argv)>3:
 assert sig and sig==sys.argv[3] and p.stat().st_uid==os.getuid() and p.stat().st_nlink==1
 p.unlink()
 assert not os.path.lexists(p)
print(json.dumps(dict(matches=ok,imported=sig)))`

const osRead = `import platform,json
a=platform.freedesktop_os_release()
print(json.dumps(dict(os=a["ID"],version=a["VERSION_ID"])))`
