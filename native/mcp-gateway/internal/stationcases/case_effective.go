package stationcases

import "context"

// Review records describe the last review, which may concern a draft.
// Only the catalogue tells us whether the published case is in effect.
// Older servers omit this field and still require a passed review.
func PCVersionAvailable(item object) bool {
	if effective, ok := item["effective"]; ok {
		return effective == true
	}
	return item["reviewed"] == true
}

func copyEffectiveness(dst, row object) error {
	if raw, present := row["effective"]; present {
		value, ok := raw.(bool)
		if !ok {
			return invalid
		}
		dst["effective"] = value
	}
	return nil
}

// getCase returns caseInfo and pendingDraft separately. Resolve only the
// former, with its own enabled project, never the browser's filter, an
// authoring receipt, or a cached list row. Both code filters on listCases
// can return substring matches, including on later pages.
func (p *Platform) pcVersion(ctx context.Context, data, item object) (bool, error) {
	active, _ := data["caseInfo"].(object)
	status := number(active["reviewStatus"])
	if status < 0 || status > 3 || active["executionMode"] != "script" ||
		active["isAutomated"] != true || active["isAutomationCompleted"] != true {
		return false, nil
	}
	labels, _ := data["caseLabels"].(object)
	if _, single := labels["project"]; !single {
		// Older project arrays (or no project dimension) do not identify
		// a single catalogue. Do not broaden the search to other projects.
		return status == 2, nil
	}
	project := str(item["project"])
	if item["projects_explicit"] != true || project == "" {
		return false, nil
	}
	id, code := number(active["caseId"]), str(active["caseCode"])
	var exact object
	seen := make(map[int64]bool)
	const size = 200
	var total int64
	for page := int64(1); page <= 8; page++ {
		result, err := p.tool(ctx, "listCases", object{"project": project, "caseCode": code, "pageNo": page, "pageSize": size})
		if err != nil {
			return false, err
		}
		rows, err := objects(result["list"])
		if page == 1 {
			total = number(result["total"])
		}
		if err != nil || number(result["pageNo"]) != page || number(result["total"]) != total ||
			len(rows) == 0 || len(rows) > size || int64(len(seen)+len(rows)) > total {
			break
		}
		for _, row := range rows {
			rowID, rowCode := number(row["caseId"]), str(row["caseCode"])
			if rowID <= 0 || seen[rowID] || rowCode == "" || (rowID == id) != (rowCode == code) {
				return false, invalid
			}
			seen[rowID] = true
			if rowID == id {
				exact = row
			}
		}
		if int64(len(seen)) == total && exact != nil {
			for _, key := range []string{"executionMode", "isAutomated", "isAutomationCompleted"} {
				if value, ok := exact[key]; ok && value != active[key] {
					return false, invalid
				}
			}
			if err := copyEffectiveness(item, exact); err != nil {
				return false, err
			}
			return PCVersionAvailable(item), nil
		}
		if int64(len(seen)) == total {
			break
		}
	}
	return false, &Error{409, "无法核对 TitanX 项目中该用例的生效版本，请刷新用例详情"}
}
