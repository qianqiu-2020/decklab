import gi,os
gi.require_version("Atspi","2.0")
from gi.repository import Atspi as A
A.set_timeout(700,1000)
A.init()
def shown(n):
    s=n.get_state_set()
    return s.contains(A.StateType.VISIBLE) and s.contains(A.StateType.SHOWING)
def children(n):
    for i in range(n.get_child_count()):
        yield n.get_child_at_index(i)
def nodes(n,d):
    yield n
    if d:
        for c in children(n):
            yield from nodes(c,d-1)
apps=[a for a in children(A.get_desktop(0)) if a.get_name() in ("gnome-shell","GNOME Shell") and os.readlink("/proc/%d/exe"%a.get_process_id())=="/usr/bin/gnome-shell"]
shell,=apps
dialogs=[n for n in nodes(shell,4) if n.get_role()==A.Role.DIALOG and shown(n)]
if not dialogs: raise SystemExit
dialog,=dialogs
items=list(nodes(dialog,7))
buttons=[b for b in items if b.get_role()==A.Role.PUSH_BUTTON and shown(b)]
if not any(n.get_role()==A.Role.LABEL and shown(n) and (n.get_name() or "").startswith(("登出 ","Log Out ")) for n in items): raise SystemExit
if not buttons: raise SystemExit
if [b.get_name() for b in buttons] not in (["取消","登出"],["Cancel","Log Out"]):
    raise SystemExit(1)
for b in buttons:
    b.clear_cache()
    focused=b.get_state_set().contains(A.StateType.FOCUSED)
    r=b.get_extents(A.CoordType.SCREEN)
    print(int(focused),r.x,r.y,r.width,r.height)
