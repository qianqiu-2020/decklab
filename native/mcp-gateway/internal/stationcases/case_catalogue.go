package stationcases

import (
	"context"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only a missing method indicates a pre-discovery server. Permission
// failures and timeouts must never cause a second, broader query.
func projectToolProperties(ctx context.Context, session *mcp.ClientSession, tool string) (object, error) {
	props, err := toolProperties(ctx, session, tool)
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeMethodNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	field, ok := props["project"]
	if !ok {
		return props, nil
	}
	param, _ := field.(object)
	if _, plural := props["projects"]; param["type"] != "string" || plural {
		return nil, invalid
	}
	return props, nil
}

func projectParameter(ctx context.Context, session *mcp.ClientSession, tool string) (bool, error) {
	props, err := projectToolProperties(ctx, session, tool)
	return props["project"] != nil, err
}

// Older servers list all cases and do not implement the project parameter.
// Negotiate it inside the same read-only session, before requesting any page.
// Never infer support from an error string or silently widen a selected scope.
func (p *Platform) listPersonalCases(ctx context.Context, page int64, name, requested, chip string) (object, error) {
	var result object
	err := p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
		scoped, err := projectParameter(ctx, session, "listCases")
		if err != nil {
			return err
		}
		args := object{"pageNo": page, "pageSize": 20, "caseName": name}
		var projects []object
		if scoped {
			raw, err := callInSession(ctx, session, "listProjects", object{})
			if err == unexpectedToolResult {
				return &Error{502, "无法读取 TitanX 项目，请检查工位接入中的个人密钥和项目查询权限"}
			}
			if err != nil {
				return err
			}
			projects, err = enabledProjects(raw)
			if err != nil {
				return err
			}
			project, err := catalogueProject(projects, requested, chip)
			if err != nil {
				return err
			}
			args["project"] = project
		} else if requested != "" {
			return &Error{409, "当前 TitanX 用例列表未提供项目筛选，请重新加载用例列表"}
		}
		value, err := callInSession(ctx, session, "listCases", args)
		if err == unexpectedToolResult {
			return &Error{502, "无法读取 TitanX 用例列表，请核对项目和用例查询权限"}
		}
		if err != nil {
			return err
		}
		data, ok := value.(object)
		if !ok {
			return invalid
		}
		result, err = p.casePage(data, page)
		if err != nil {
			return err
		}
		if projects != nil {
			result["projects"], result["project"] = projects, args["project"]
		}
		return nil
	})
	return result, err
}

// Use only enabled codes, not display names. A stable default prevents a
// different upstream ordering from changing the project between pages.
func catalogueProject(projects []object, requested, chip string) (string, error) {
	var first, match string
	for _, project := range projects {
		code := str(project["code"])
		if code == requested {
			return code, nil
		}
		if first == "" || code < first {
			first = code
		}
		if chip != "" && strings.EqualFold(code, chip) && (match == "" || code == chip || match != chip && code < match) {
			match = code
		}
	}
	if requested != "" {
		return "", &Error{409, "所选 TitanX 项目已不可用，请重新加载用例列表"}
	}
	if first == "" {
		return "", &Error{409, "暂无可用的 TitanX 项目，请检查项目是否启用及个人密钥权限"}
	}
	if match != "" {
		return match, nil
	}
	return first, nil
}
