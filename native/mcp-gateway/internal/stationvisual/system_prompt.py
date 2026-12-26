import gi,sys
gi.require_version("Atspi","2.0")
from gi.repository import Atspi as A
A.set_timeout(700,1000)
A.init()
S=A.StateType

def children(n):
    for i in range(n.get_child_count()):
        yield n.get_child_at_index(i)

def shown(n, depth):
    if depth:
        for c in children(n):
            if c and c.get_state_set().contains(S.SHOWING):
                yield c
                yield from shown(c, depth-1)

shell,=[a for a in children(A.get_desktop(0)) if a.get_process_id()==int(sys.argv[1])]
dialog,=[n for n in shown(shell,4) if n.get_role()==A.Role.DIALOG]
field,=[n for n in shown(dialog,12) if n.get_role()==A.Role.PASSWORD_TEXT]
field.clear_cache()
s=field.get_state_set()
if all(s.contains(v) for v in (S.FOCUSED,S.VISIBLE,S.ENABLED,S.EDITABLE,S.SENSITIVE)):
    print("empty" if field.get_character_count()==0 else "filled")
