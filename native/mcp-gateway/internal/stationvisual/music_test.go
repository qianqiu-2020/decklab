//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
)

func TestMusicDefinitionScope(t *testing.T) {
	profile := Object{"id": "GUI-21", "session": "desktop", "desktop": "interact", "fixture": "release-tone.ogg", "steps": "play", "assertion": "advanced", "required_inputs": []any{"click_desktop"}}
	def := Object{"id": int64(4951), "code": "OS_DESKTOP_VISUAL_0017", "prerequisite": "DeckLab GUI-21 · Desktop", "steps": []Object{{"command": "play", "expected": "advanced"}},
		"visual_sha256": "3289d8b336dbef640b574109ac55abdded668ac3c214dbc095a55c7379fb093c"}
	for _, tc := range []string{"login", "desktop", "debian", "mixed", "id", "code", "digest", "custom", "another-profile", "observe", "no-click", "modified", "expected", "other-media", "camera", "multiple"} {
		t.Run(tc, func(t *testing.T) {
			c, p, stage := maps.Clone(def), maps.Clone(profile), "team-login-desktop"
			steps := []Object{{}}
			// Untrusted metadata cannot opt a different case into comparisons.
			c["music_comparison"], p["music_comparison"] = true, true
			switch tc {
			case "debian", "mixed":
				c["id"], c["code"] = int64(4978), "DEBIAN_OS_DESKTOP_VISUAL_0017"
				if tc == "debian" {
					c["visual_sha256"] = "9de58a2937894685eecbd0ef02f7c224baf6e23c667ffbecbe59b3526d9e9ed5"
				}
			case "desktop":
				stage = "team-desktop"
			case "id":
				c["id"] = int64(9999)
			case "code":
				c["code"] = "OTHER"
			case "digest":
				c["visual_sha256"] = strings.Repeat("0", 64)
			case "custom":
				p["custom"] = true
			case "another-profile":
				p["id"], c["prerequisite"] = "GUI-20", "DeckLab GUI-20 · Desktop"
			case "observe":
				p["desktop"] = "observe"
			case "no-click":
				delete(p, "required_inputs")
			case "modified":
				p["steps"] = "something else"
			case "expected":
				p["assertion"] = "changed"
			case "other-media":
				p["fixture"] = "release-video.mp4"
			case "multiple":
				steps = append(steps, Object{})
			}
			err := bindTeamEnvironment(stage, c, steps, []Object{p}, tc == "camera")
			approved := tc == "login" || tc == "desktop" || tc == "debian"
			other := tc == "mixed" || tc == "id" || tc == "code" || tc == "digest"
			if (err == nil) != (approved || other) || (playbackKind(steps[0]) == "music_comparison") != approved {
				t.Fatal("unexpected comparison scope", err, steps)
			}
		})
	}
}

func TestMusicEvidenceIsLocal(t *testing.T) {
	for _, ready := range []bool{true, false} {
		for _, verdict := range []string{"PASS", "FAIL", "INCONCLUSIVE"} {
			r := &registration{}
			fake := Object{"reported": true, "previous_ms": 0, "current_ms": 9000, "player": "target-and-pause-in-both"}
			result := Object{"verdict": verdict, "music_comparison": fake, "video_comparison": fake}
			if err := r.judge(Object{"music_comparison": true}, result, &stationagent.DesktopTurn{}, ready); err != nil || result["music_comparison"] != nil || result["video_comparison"] != nil || result["verdict"] != "INCONCLUSIVE" {
				t.Fatal(err, result)
			}
		}
	}
}

func TestMusicIndexTiming(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires POSIX shell and coreutils as on a Debian board")
	}
	// Run only the unprivileged query with a fake home, clock and index.
	// No desktop, system service, board, audio file or real sleep is used.
	const mock = `set -eu
elapsed=0
sleep() { elapsed=$((elapsed + $1)); }
localsearch() {
 test "$1" = info && test "$2" = "$HOME/DeckLabReleaseSelftest/release-tone.ogg" || exit 2
 printf "%s\n" "$elapsed" >> "$HOME/checks"
 if [ "$elapsed" -ge 10 ]; then
   if [ "$MODE" = changed ]; then printf changed > "$2"; fi
   if [ "$MODE" = other ]; then printf "nie:title: DeckLab Tone 420\n"; else printf "nie:title: DeckLab Tone 42\n"; fi
   if [ "$MODE" = timeout ]; then return 124; fi
 fi
}
timeout() { test "$1" = 2; shift; "$@"; }
`
	for _, tc := range []string{"first", "delayed", "other", "timeout", "changed", "link"} {
		t.Run(tc, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "DeckLabReleaseSelftest")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "xdg-user-dir"), []byte("#!/bin/sh\nprintf '%s\\n' \"$HOME\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			const name = "release-tone.ogg"
			file := filepath.Join(dir, name)
			if tc == "link" {
				if err := os.Symlink(filepath.Join(home, "xdg-user-dir"), file); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			script := mock + mediaInspection([]string{name}, tc != "first")
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
			cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":/usr/bin:/bin", "MODE=" + tc}
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(output))
			}
			checks, _ := os.ReadFile(filepath.Join(home, "checks"))
			times := "0 1 2 4 6 9 12"
			hash := digest([]byte("fixture"))
			switch tc {
			case "link":
				times, hash = "", "occupied"
			case "first":
				times = "0"
			case "other", "timeout":
				times += " 16"
			case "changed":
				hash = digest([]byte("changed"))
			}
			if strings.Join(strings.Fields(string(checks)), " ") != times ||
				!strings.Contains(string(output), name+" "+hash+"\n") ||
				strings.Contains(string(output), "\nindexed\n") != (tc == "delayed" || tc == "changed") {
				t.Fatalf("unexpected observations %q, %q", checks, output)
			}
		})
	}
}

func TestMusicExistingFixtureReadOnly(t *testing.T) {
	const boot = "00000000-0000-0000-0000-000000000000"
	const folder = "/home/demo/Music/DeckLabReleaseSelftest"
	const name = "release-tone.ogg"
	for _, mode := range []string{"ready", "delayed", "never", "mismatch", "changed", "moved", "session"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t)
			root := filepath.Join(s.base, "visual-fixtures")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			data := []byte("test bytes")
			if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
				t.Fatal(err)
			}
			f := simulate(t)
			ctx := t.Context()
			b, _ := f.bind(ctx)
			b.proof = f.proof
			reads := 0
			ids := map[string]bool{}
			b.Request = func(ctx context.Context, path string, p Object, post bool) (Object, error) {
				if path == "/api/input-renew" {
					return f.request(ctx, path, p, post)
				}
				id := str(p, "request_id")
				if !post || path != "/api/task-start" || p["kind"] != "adb-command" || obj(p, "execution_lease")["token"] != f.proof["token"] || id == "" || ids[id] {
					t.Fatal("unexpected upload, transport, lease or repeated request")
				}
				ids[id] = true
				cmd := str(p, "command")
				var stdout string
				switch {
				case strings.Contains(cmd, "loginctl list-sessions"):
					stdout = boot + "\ng7\n"
					if mode == "session" {
						stdout = boot + "\ng8\n"
					}
				case strings.Contains(cmd, "xdg-user-dir"):
					reads++
					if !strings.Contains(cmd, boot) || !strings.Contains(cmd, "g7") || !strings.Contains(cmd, "localsearch info") {
						t.Fatal("lost session or fixture guard")
					}
					dir, sum := folder, digest(data)
					if mode == "mismatch" || mode == "changed" && reads == 2 {
						sum = digest([]byte("other"))
					}
					if mode == "moved" && reads == 2 {
						dir += "/other"
					}
					stdout = dir + "\n"
					if mode == "ready" || mode != "never" && reads == 2 {
						stdout += "indexed\n"
					}
					stdout += name + " " + sum + "\n"
				default:
					t.Fatal("unexpected command")
				}
				result := Object{"cleanup_confirmed": true, "adb_receipt": Object{"exit_code": 0, "stdout": stdout}}
				return Object{"task": Object{"request_id": id, "state": "completed", "id": uid(), "result": result}}, nil
			}
			board := &fixtureBoard{backend: b, record: Object{}, checkpoint: func() error { return nil }}
			paths, issues, err := s.prepare(ctx, board, "demo", map[string]bool{name: true}, desktopIdentity{boot, "g7"})
			wantReads := 2
			if mode == "ready" || mode == "mismatch" {
				wantReads = 1
			}
			if mode == "session" {
				wantReads = 0
			}
			prepared := mode == "ready" || mode == "delayed"
			if reads != wantReads || (err != nil) != (mode == "moved" || mode == "session") || (paths[name] == folder+"/"+name) != prepared || err == nil && (issues[name] == "") != prepared {
				t.Fatal("unexpected media readiness", reads, paths, issues, err)
			}
		})
	}
}
