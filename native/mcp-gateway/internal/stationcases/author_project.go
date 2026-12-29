package stationcases

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Older tools use projects[] on both writes. On the new service project is a
// required code at creation and immutable thereafter. Never try two writes.
func (p *Platform) writeDefinition(ctx context.Context, name string, args object, immutable bool) (object, error) {
	var result object
	err := p.authorWriter().withMCPSession(ctx, func(session *mcp.ClientSession) error {
		single, err := projectParameter(ctx, session, "createCase")
		if err != nil {
			return err
		}
		if name == "updateCase" && single != immutable {
			return &Error{409, "项目格式已改变，请重新读取 TitanX 用例后再修改"}
		}
		if single {
			if str(args["caseType"]) == "" {
				return &Error{400, "当前 TitanX 要求选择用例类型"}
			}
			if name == "updateCase" {
				fields, err := toolProperties(ctx, session, name)
				if err != nil {
					return err
				}
				if fields["project"] != nil || fields["projects"] != nil || fields["caseType"] == nil {
					return &Error{409, "无法核对 TitanX 的项目更新规则，请在平台核对用例"}
				}
			}
			if name == "createCase" {
				projects, _ := args["projects"].([]string)
				if len(projects) != 1 {
					return &Error{400, "当前 TitanX 要求选择且只选择一个所属项目"}
				}
				if len(projects[0])+1+len(str(args["codePrefix"]))+5 > 100 {
					return &Error{400, "加上项目前缀后编号太长，请缩短编号前缀"}
				}
				args["project"] = projects[0]
			}
			delete(args, "projects")
		}
		value, err := callInSession(ctx, session, name, args)
		if err != nil {
			return err
		}
		var ok bool
		if result, ok = value.(object); !ok {
			return invalid
		}
		return nil
	})
	return result, err
}

// The project prefix is added by TitanX. Do not accept an unrelated project's
// number as a receipt, or construct the case code from the input.
func allocatedCode(code, prefix, project string) bool {
	if project != "" {
		n := len(project)
		if len(code) <= n || code[n] != '_' || !strings.EqualFold(code[:n], project) {
			return false
		}
		code = code[n+1:]
	}
	seq, ok := strings.CutPrefix(code, prefix+"_")
	return ok && definitionSeq.MatchString(seq)
}
