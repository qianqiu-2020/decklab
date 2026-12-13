package stationflash

import (
	"strings"
	"testing"
)

func TestWrittenSystem(t *testing.T) {
	sha := strings.Repeat("a", 64)
	os := func(storage, partition, digest, family string) Document {
		return Document{"storage": storage, "partition": partition, "sha256": digest, "content": Document{"os": Document{"id": family}}}
	}
	system := func(kind, storage, part string) Document {
		return Document{"kind": kind, "storage": storage, "partition": part, "sha256": sha}
	}
	normal := system("partition", "mmc:1", "os")
	info := os("mmc:1", "os", sha, " \"DEBIAN\" ")
	for _, tc := range []struct {
		name     string
		write    Document
		metadata []any
		want     string
		affected bool
	}{
		{"matched", normal, []any{info}, "debian", true},
		{"empty", nil, []any{info}, "", false},
		{"image name only", normal, []any{Document{"name": "debian.img"}}, "", true},
		{"storage", normal, []any{os("mmc:2", "os", sha, "bianbu")}, "", true},
		{"partition", normal, []any{os("mmc:1", "os-new", sha, "bianbu")}, "", true},
		{"digest", normal, []any{os("mmc:1", "os", strings.Repeat("b", 64), "bianbu")}, "", true},
		{"unknown", normal, []any{os("mmc:1", "os", sha, "other")}, "", true},
		{"conflicting", normal, []any{info, os("mmc:1", "os", sha, "bianbu")}, "", true},
		{"same", normal, []any{info, info}, "debian", true},
		{"firmware", system("disk", "NOR", "os"), []any{os("NOR", "os", sha, "debian")}, "", false},
		{"mtd", system("partition", "mTD", "os"), nil, "", false},
		{"gpt", Document{"target": "GPT"}, nil, "", true},
		{"rootfs", system("partition", "sd", "RootFS"), nil, "", true},
		{"data", system("partition", "sd", "data"), nil, "", false},
		{"disk missing", system("disk", "sd", ""), nil, "", true},
		{"disk", system("disk", "sd", ""), []any{os("sd", "", sha, "buildroot")}, "buildroot", true},
		{"unusual name", system("partition", "sd", "custom"), []any{os("sd", "custom", sha, "bianbu")}, "bianbu", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, affects := WrittenSystem(Document{"executor_plan": Document{"writes": []any{tc.write}}, "payload_metadata": tc.metadata})
			if got != tc.want || affects != tc.affected {
				t.Fatalf("got %q %t, want %q %t", got, affects, tc.want, tc.affected)
			}
		})
	}
}
