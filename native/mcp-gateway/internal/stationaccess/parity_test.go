//go:build decklab_registry_slice

package stationaccess

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The Python release is the compatibility oracle, never a service dependency.
func reference(t *testing.T, folder, script string) {
	t.Helper()
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("no reference runtime")
	}
	cmd := exec.CommandContext(t.Context(), python, "-IB", "-c", `
import sys,json,os
from pathlib import Path
os.umask(0o077)
sys.path.insert(0,str(Path.cwd()))
root=Path(sys.argv[1])
from decklab_core.agent_grants import AgentGrantStore
from decklab_core import collaboration as c
`+script, folder)
	cmd.Dir = "../../../.."
	if e = cmd.Run(); e != nil {
		t.Fatalf("reference checks: %v", e)
	}
}

func TestGrantFileRoundTrip(t *testing.T) {
	folder := t.TempDir()
	reference(t, folder, `
store=AgentGrantStore(root/'file.db')
session,member=store.invite_collaborator("Member","operator",True,600)
token,grant=store.issue("device","sample",issuer=member["id"])
password=os.urandom(24).hex()
(root/'keys').write_text(json.dumps([session,token,password,store.open_admin_session(password)]))
store.close()
`)
	raw, e := os.ReadFile(filepath.Join(folder, "keys"))
	var keys [4]string
	if e != nil || json.Unmarshal(raw, &keys) != nil {
		t.Fatal("missing reference")
	}
	ctx := t.Context()
	s := openFixture(t, filepath.Join(folder, "file.db"))
	m, e := s.Member(ctx, keys[0])
	if e != nil || m.Name != "Member" || !m.Delegate || !s.Admin(ctx, keys[3], keys[2]) {
		t.Fatal("member/admin mismatch", e)
	}
	grant, e := s.Lookup(ctx, keys[1], "mcp", nil)
	if e != nil || grant.Issuer != m.ID || grant.Serial != "sample" || grant.Role != "operator" {
		t.Fatal(e)
	}
	m.Role = "observer"
	if changed, e := s.Change(ctx, m, false); e != nil || !changed {
		t.Fatal("change", e)
	}
	token, _, e := s.Issue(ctx, GrantRequest{Scope: "all", Issuer: m.ID})
	if e != nil {
		t.Fatal(e)
	}
	session, e := s.OpenAdmin(ctx, keys[2])
	if e != nil {
		t.Fatal(e)
	}
	raw, _ = json.Marshal([]string{session, token})
	if e = os.WriteFile(filepath.Join(folder, "returned"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	s.Close()
	reference(t, folder, `
store=AgentGrantStore(root/'file.db')
session,token,password,old=json.loads((root/'keys').read_bytes())
admin,new=json.loads((root/'returned').read_bytes())
assert store.collaborator(session)["role"]=="observer"
assert not store.lookup(token)
assert store.lookup(new)["role"]=="observer"
assert store.admin_session(old,password) and store.admin_session(admin,password)
assert store.revoke(store.lookup(new)["id"])
store.close()
`)
	s = openFixture(t, filepath.Join(folder, "file.db"))
	pending, e := s.Pending(ctx)
	if e != nil || len(pending) != 2 {
		t.Fatalf("lost notification: %v, %d", e, len(pending))
	}
}

func TestAdmissionCompatibility(t *testing.T) {
	folder := t.TempDir()
	reference(t, folder, `
paths=set().union(*(v for k,v in vars(c).items() if k.isupper() and isinstance(v,frozenset) and not k.endswith("TOOLS")))
paths.update("task-start agent-share agent-grants agent-revoke team-test-cases board-test-cases adb-connect ssh-connect session-result unknown".split())
cases=[(method,n,None) for n in sorted(paths) for method in ("GET","POST")]
for k in list(c.MAINTAIN_TASKS|c.OPERATE_TASKS)+["board-test","serial-command","ssh-command","adb-command","other",None,{}]:
 for extra in ({},{"source":"unknown"},{"retry":False},{"recover_from":"task"},{"association":"usb"},{"init_boot_marker":True}):
  cases.append(("POST","task-start",dict(extra,kind=k)))
for action in list(c.FASTBOOT_SEQUENCE_ACTIONS|c.BOARD_IMAGE_WORKSPACE_ACTIONS)+[None,{},1,"eeprom-read","other"]:
 for n in ("flash-target","image-workspace"):
  cases.append(("POST",n,{"action":action}))
rows=[]
for role in c.ROLES:
 for delegate in (True,False):
  member=dict(role=role,delegate=delegate)
  for agent in (True,False):
   for method,n,p in cases:
    result=c.allows(member,method,"/api/"+n,p,agent=agent)
    rows.append(dict(member=member,agent=agent,method=method,path="/api/"+n,p=p,ok=result))
(root/'cases').write_text(json.dumps(rows))
`)
	var cases []struct {
		Member       Member
		Agent, OK    bool
		Method, Path string
		P            map[string]any
	}
	raw, e := os.ReadFile(filepath.Join(folder, "cases"))
	if e != nil || json.Unmarshal(raw, &cases) != nil || len(cases) < 2400 {
		t.Fatal("missing cases")
	}
	for _, tc := range cases {
		if tc.Member.Allows(tc.Method, tc.Path, tc.P, tc.Agent) != tc.OK {
			t.Fatalf("permission mismatch: %+v", tc)
		}
	}
	t.Logf("compared %d access decisions", len(cases))
}

func TestBatchFiltering(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`{"kind":"flash-inspect","flash":{"parent_task_id":"x"},"request_id":"identify-usb-x-slot3"}`, true},
		{`{"kind":"flash-inspect","flash":{"parent_task_id":"x"},"request_id":"identify-usb-y-slot0"}`, false},
		{`{"kind":"hardware-enter-download","result":{"operation":"identify-batch"}}`, true},
		{`{"kind":"hardware-enter-download","flash":{"identify_batch":{}}}`, true},
		{`{"kind":"hardware-enter-download","flash":{"identify_batch":null}}`, false},
	} {
		var task map[string]any
		if json.Unmarshal([]byte(tc.raw), &task) != nil || IdentificationBatch(task) != tc.want {
			t.Fatal(tc.raw)
		}
	}
}
