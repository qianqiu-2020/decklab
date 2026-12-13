package stationflash

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"

	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

type Example struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Script      string   `json:"script"`
	Files       []string `json:"files"`
	Data        []byte   `json:"-"`
	Digest      string   `json:"-"`
}

var (
	exampleID   = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	exampleFile = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	badExample  = &Failure{Status: 503, Message: "invalid bundled Fastboot examples"}
)

func Examples(dir string) ([]Example, error) {
	out := []Example{}
	if dir == "" {
		return out, nil
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, badExample
	}
	defer root.Close()
	const name = "fastboot-examples.json"
	if _, e = root.Lstat(name); errors.Is(e, os.ErrNotExist) {
		return out, nil
	}
	edition, e := regular(root, "release-edition.txt", 128)
	if e != nil || strings.TrimSpace(string(edition)) != "internal" {
		return nil, badExample
	}
	data, e := regular(root, name, 8<<20)
	if e != nil {
		return nil, badExample
	}
	value, e := strictjson.Decode(data)
	doc, _ := value.(Document)
	rows, _ := doc["examples"].([]any)
	if e != nil || len(doc) != 2 || doc["version"] != json.Number("1") || len(rows) == 0 || len(rows) > 32 {
		return nil, badExample
	}
	seen := map[string]bool{}
	for _, item := range rows {
		row, _ := item.(Document)
		ex := Example{ID: str(row, "id"), Name: str(row, "name"), Description: str(row, "description"), Script: str(row, "script")}
		files := sub(row, "files")
		if len(row) != 5 || !exampleID.MatchString(ex.ID) || seen[ex.ID] || !SequenceName(ex.Name) || len(files) != 1 || ex.Description == "" || utf8.RuneCountInString(ex.Description) > 500 || strings.IndexFunc(ex.Description, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return nil, badExample
		}
		for file := range files {
			f := sub(files, file)
			if !exampleFile.MatchString(file) || file == "." || file == ".." || len(f) != 2 {
				return nil, badExample
			}
			ex.Files = []string{file}
			ex.Digest = str(f, "sha256")
			ex.Data, e = base64.StdEncoding.Strict().DecodeString(str(f, "base64"))
			if e != nil || len(ex.Data) == 0 || len(ex.Data) > 1<<20 || checksum(ex.Data) != ex.Digest {
				return nil, badExample
			}
			const alias = "1234567890abcdef12345678"
			steps, _, e := ParseSequence(ex.Script, map[string]string{file: alias})
			if e == nil && len(steps) == 3 && steps[0].Command == "getvar:version" {
				steps = steps[1:]
			}
			if e != nil || len(steps) != 2 || steps[0].File != alias || steps[1].Command != "continue" || strings.Contains(ex.Script, "download "+alias) {
				return nil, badExample
			}
		}
		seen[ex.ID] = true
		out = append(out, ex)
	}
	return out, nil
}
