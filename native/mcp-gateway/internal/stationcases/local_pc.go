package stationcases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/strictjson"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// Local PC debugging uses a bounded Shell subset. It must work without
// Edge or a platform login. Never give a saved case the Web process's
// filesystem, environment, subprocesses or an unscoped board client.
type PCProgram struct {
	file     *syntax.File
	commands map[uint]PCCommand
	Channels []string
	Digest   string
}

type PCCommand struct {
	Channel, Command string
	Timeout          int
}

func (p *PCProgram) Calls() int { return len(p.commands) }

var errUnsupported = errors.New("本机上位机调试仅支持条件判断、文本输出和指定通路的 case-cli exec")
var pcFormat = regexp.MustCompile(`^(?:[^%]|%[sd%])*$`)

// Resolve every board command before dispatch, even inside untaken
// branches. No substitution of command results into a later board write.
func staticArg(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range w.Parts {
		switch v := part.(type) {
		case *syntax.SglQuoted:
			b.WriteString(v.Value)
		case *syntax.Lit:
			if strings.ContainsAny(v.Value, "\\~*?[") {
				return "", false
			}
			b.WriteString(v.Value)
		case *syntax.DblQuoted:
			for _, inner := range v.Parts {
				l, ok := inner.(*syntax.Lit)
				if !ok || strings.Contains(l.Value, "\\") {
					return "", false
				}
				b.WriteString(l.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func pcExec(args []string) (PCCommand, bool) {
	var c PCCommand
	if len(args) < 4 || args[0] != "exec" {
		return c, false
	}
	args = args[1:]
	for len(args) > 2 {
		k, v, ok := strings.Cut(args[0], "=")
		args = args[1:]
		if !ok {
			v, args = args[0], args[1:]
		}
		switch k {
		case "--channel":
			if c.Channel != "" || !slices.Contains([]string{"uart", "serial", "adb", "ssh"}, v) {
				return c, false
			}
			c.Channel = v
			if v == "uart" {
				c.Channel = "serial"
			}
		case "--timeout":
			d, e := time.ParseDuration(v)
			if c.Timeout != 0 || e != nil || d < time.Second || d > 180*time.Second || d%time.Second != 0 {
				return c, false
			}
			c.Timeout = int(d / time.Second)
		default:
			return c, false
		}
	}
	if c.Channel == "" || len(args) != 2 || args[0] != "--" || len(args[1]) > 2048 || strings.TrimSpace(args[1]) == "" {
		return c, false
	}
	c.Command = args[1]
	return c, true
}

func (p *PCProgram) checkCall(c *syntax.CallExpr) bool {
	if len(c.Assigns) != 0 {
		if len(c.Args) != 0 || len(c.Assigns) != 1 {
			return false
		}
		a := c.Assigns[0]
		if a.Name == nil || a.Value == nil || a.Append || a.Index != nil || a.Array != nil ||
			slices.Contains([]string{"IFS", "HOME", "PATH", "PWD", "OLDPWD", "CASE_RUN_ID"}, a.Name.Value) {
			return false
		}
		if _, ok := staticArg(a.Value); ok {
			return true
		}
		// Only capture one literal board call, never recursively concatenate
		// unbounded expansions or build an executable command from output.
		if len(a.Value.Parts) != 1 {
			return false
		}
		_, ok := a.Value.Parts[0].(*syntax.CmdSubst)
		return ok
	}
	if len(c.Args) == 0 {
		return false
	}
	switch c.Args[0].Lit() {
	case "echo", "true", "false", ":", "exit":
		return true
	case "test", "[":
		// Require a literal operator at review time. The handler repeats the
		// check after field expansion before the interpreter runs the test.
		words := make([]string, len(c.Args))
		for i, w := range c.Args {
			words[i], _ = staticArg(w)
		}
		words[0] = c.Args[0].Lit()
		return validPCTest(words)
	case "set":
		return len(c.Args) == 2 && slices.Contains([]string{"-e", "-u", "-eu", "-ue"}, c.Args[1].Lit())
	case "printf":
		if len(c.Args) < 2 {
			return false
		}
		form, ok := staticArg(c.Args[1])
		return ok && pcFormat.MatchString(form)
	case "case-cli":
		var args []string
		for _, w := range c.Args[1:] {
			s, ok := staticArg(w)
			if !ok {
				return false
			}
			args = append(args, s)
		}
		command, ok := pcExec(args)
		if !ok || p.Calls() >= 16 {
			return false
		}
		p.commands[c.Pos().Offset()] = command
		if !slices.Contains(p.Channels, command.Channel) {
			p.Channels = append(p.Channels, command.Channel)
		}
		return true
	}
	return false
}

func CompilePC(script string) (*PCProgram, error) {
	if len(script) > 8192 || ShellTarget(script) != "pc" {
		return nil, errors.New("请核对上位机脚本及 # @case.target pc 声明")
	}
	file, e := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(script), "")
	if e != nil || len(file.Stmts) == 0 {
		return nil, errors.New("上位机脚本为空或不符合 POSIX Shell 语法")
	}
	sum := sha256.Sum256([]byte(script))
	p := &PCProgram{file: file, commands: make(map[uint]PCCommand), Digest: hex.EncodeToString(sum[:])}
	// Positive list. No loops, functions, eval, pipes, background jobs,
	// file tests, redirections, arithmetic or unbounded substitutions.
	nodes := 0
	syntax.Walk(file, func(node syntax.Node) bool {
		if node == nil || e != nil {
			return false
		}
		nodes++
		ok := true
		switch v := node.(type) {
		case *syntax.File, *syntax.Word, *syntax.SglQuoted, *syntax.DblQuoted, *syntax.IfClause, *syntax.Assign:
		case *syntax.Lit:
			ok = !strings.HasPrefix(v.Value, "~")
		case *syntax.Stmt:
			ok = !v.Background && len(v.Redirs) == 0
		case *syntax.BinaryCmd:
			ok = v.Op == syntax.AndStmt || v.Op == syntax.OrStmt
		case *syntax.CallExpr:
			ok = p.checkCall(v)
		case *syntax.CmdSubst:
			ok = len(v.Stmts) == 1
			if ok {
				c, _ := v.Stmts[0].Cmd.(*syntax.CallExpr)
				ok = c != nil && len(c.Args) > 0 && c.Args[0].Lit() == "case-cli"
			}
		case *syntax.ParamExp:
			ok = !v.Excl && !v.Length && v.Index == nil && v.Exp == nil && v.Repl == nil && v.Slice == nil &&
				!slices.Contains([]string{"HOME", "PWD", "OLDPWD", "PATH", "PPID", "UID", "EUID", "$", "0"}, v.Param.Value)
		default:
			ok = false
		}
		if !ok || nodes > 512 {
			e = fmt.Errorf("第 %d 行无法在本机调试。%w", node.Pos().Line(), errUnsupported)
		}
		return e == nil
	})
	if e != nil {
		return nil, e
	}
	return p, nil
}

type pcOutput struct {
	bytes.Buffer
	overflow bool
}

func (o *pcOutput) Write(b []byte) (int, error) {
	if o.Len()+len(b) > 64<<10 {
		o.overflow = true
		return 0, io.ErrShortWrite
	}
	return o.Buffer.Write(b)
}
func (o *pcOutput) WriteString(s string) (int, error) { return o.Write([]byte(s)) }

func validPCTest(args []string) bool {
	words := args[1:]
	if args[0] == "[" {
		if len(words) == 0 || words[len(words)-1] != "]" {
			return false
		}
		words = words[:len(words)-1]
	}
	return len(words) == 2 && (words[0] == "-z" || words[0] == "-n") ||
		len(words) == 3 && slices.Contains([]string{"=", "!=", "-eq", "-ne", "-lt", "-le", "-gt", "-ge"}, words[1])
}

func checkBuiltin(_ context.Context, args []string) ([]string, error) {
	switch args[0] {
	case "case-cli", "set", "echo", "printf", "exit", "true", "false", ":":
		return args, nil
	case "[", "test":
		if validPCTest(args) {
			return args, nil
		}
	}
	return nil, errUnsupported
}

func (p *PCProgram) Run(ctx context.Context, runID string, dispatch func(PCCommand) (string, error)) (int, error) {
	var log pcOutput
	var stopped error
	run, err := interp.New(
		interp.Env(expand.ListEnviron("CASE_RUN_ID="+runID)), interp.Params("-f"), interp.StdIO(nil, &log, io.Discard),
		interp.OpenHandler(func(context.Context, string, int, fs.FileMode) (io.ReadWriteCloser, error) {
			return nil, fs.ErrPermission
		}),
		interp.ReadDirHandler2(func(context.Context, string) ([]fs.DirEntry, error) { return nil, fs.ErrPermission }),
		interp.StatHandler(func(context.Context, string, bool) (fs.FileInfo, error) { return nil, fs.ErrPermission }),
		interp.CallHandler(checkBuiltin),
		interp.ExecHandler(func(ctx context.Context, args []string) error {
			h := interp.HandlerCtx(ctx)
			c, ok := p.commands[h.Pos.Offset()]
			got, valid := pcExec(args[1:])
			if !ok || !valid || c != got || args[0] != "case-cli" || stopped != nil || log.overflow {
				return errUnsupported
			}
			out, e := dispatch(c)
			if e != nil {
				stopped = e
				return e
			}
			if len(out) > 64<<10 {
				stopped = errors.New("板端返回过长，无法核对")
				return stopped
			}
			_, e = io.WriteString(h.Stdout, out)
			return e
		}))
	if err != nil {
		return -1, errUnsupported
	}
	err = run.Run(ctx, p.file)
	if stopped != nil {
		return -1, stopped
	}
	if err != nil {
		var exit interp.ExitStatus
		if errors.As(err, &exit) {
			return int(exit), errors.New("上位机脚本退出码非零")
		}
		return -1, errUnsupported
	}
	if log.overflow {
		return 0, errors.New("上位机脚本输出过长，不能确认结果")
	}
	marked := false
	for _, line := range strings.Split(log.String(), "\n") {
		if !strings.Contains(line, "##CASE_RESULT##") {
			continue
		}
		value, e := strictjson.Decode([]byte(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "##CASE_RESULT##"))))
		result, _ := value.(map[string]any)
		if marked || e != nil || result["run_id"] != runID || result["result"] != "PASS" {
			return 0, errors.New("上位机结果标记未确认本次通过")
		}
		marked = true
	}
	return 0, nil
}
