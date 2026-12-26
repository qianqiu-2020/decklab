//go:build decklab_registry_slice

package stationvisual

import (
	"decklab/mcp-gateway/internal/stationowner"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"unicode"
)

func (s *Service) accountPath(serial string) string {
	return filepath.Join(s.base, "visual-login-accounts", digest([]byte(serial))+".json")
}
func validAccount(a Object) bool {
	_, ok := a["allow_mcp"].(bool)
	password := str(a, "password")
	if len(a) != 3 || !ok || !accountPattern.MatchString(str(a, "username")) || password == "" || !fits(password, 256) {
		return false
	}
	for _, r := range password {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
func (s *Service) loadAccount(serial string) (Object, string, error) {
	path := s.accountPath(serial)
	raw, err := stationowner.ReadPrivate(path, 8192)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	var a Object
	if err != nil || json.Unmarshal(raw, &a) != nil || !validAccount(a) {
		return nil, "", problem(503, "专用登录账号配置无效")
	}
	st, e := os.Stat(path)
	if e != nil {
		return nil, "", e
	}
	return a, accountRevision(st), nil
}

// Account deliberately exposes neither the secret nor a hash of the secret.
// Its optimistic concurrency token identifies the atomic file replacement.
func (s *Service) Account(serial string, owner bool, change Object) (Object, error) {
	if serial == "" {
		return nil, problem(400, "请选择在线板卡及当前连接")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, rev, e := s.loadAccount(serial)
	if e != nil {
		return nil, e
	}
	if change != nil {
		if !owner {
			return nil, problem(403, "只有主访问凭证可以设置专用登录账号")
		}
		for id, sn := range s.active {
			if sn != serial {
				continue
			}
			run, err := s.readLocked(id, "web", serial)
			if err != nil || run["stage"] == "initial-user" || has(run, "initial_user_run_id") {
				return nil, problem(409, "正在创建或验证首个用户，请等本次运行结束后再修改专用账号")
			}
		}
		if has(change, "expected_revision") && change["expected_revision"] != rev {
			return nil, &Error{409, "专用测试账号已变化，请重新打开读取", "visual-login-account-changed"}
		}
		path := s.accountPath(serial)
		switch change["action"] {
		case "remove":
			if change["expected_username"] != nil {
				expected := str(change, "expected_username")
				if expected == "" {
					return nil, problem(400, "请选择要移除的专用测试账号")
				}
				if a != nil && a["username"] != expected {
					return nil, problem(409, "专用测试账号已变化，请重新读取")
				}
			}
			if e = os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
				return nil, e
			}
		case "save":
			user, password := change["username"], change["password"]
			if password == "" && a != nil && user == a["username"] {
				password = a["password"]
			}
			allow, ok := change["allow_mcp"]
			if !ok {
				allow = false
			}
			next := Object{"username": user, "password": password, "allow_mcp": allow}
			if !validAccount(next) {
				return nil, problem(400, "请填写专用测试用户名和口令")
			}
			if e = saveJSON(path, next); e != nil {
				return nil, e
			}
		default:
			return nil, problem(400, "请选择保存或移除账号")
		}
		a, rev, e = s.loadAccount(serial)
		if e != nil {
			return nil, e
		}
	}
	result := Object{"password_saved": a != nil, "allow_mcp": a["allow_mcp"] == true}
	if owner {
		result["revision"], result["username"] = rev, str(a, "username")
	} else {
		result["can_edit"] = false
	}
	return result, nil
}

// TitanX uses the same disposable identity for every desktop image. The
// revision identifies the convention on one board, never a password file.
// Do not persist it over a saved login for an existing installation.
const TestUser = "bianbu"

func testRevision(serial string) string {
	return digest([]byte("titanx-first-user-v1\x00" + serial))
}

// TestAccount is the existing login preflight shape. password_saved means
// the runner already has a credential, not that a user exists on the board.
func TestAccount(serial string) Object {
	return Object{"source": "titanx", "username": TestUser, "revision": testRevision(serial),
		"password_saved": true, "allow_mcp": true}
}

func (s *Service) loginAccount(serial, revision string) (Object, string, error) {
	if revision == testRevision(serial) {
		a := TestAccount(serial)
		a["password"] = TestUser
		return a, revision, nil
	}
	// Prior dedicated accounts can still be selected by their own revision.
	// Never fall back to them if a test image or its login cannot be verified.
	return s.loadAccount(serial)
}
