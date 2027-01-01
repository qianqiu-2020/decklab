package stationapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
)

var errPlanImageChanged = errors.New("板卡镜像或核对记录已变化，请重新生成计划")

func DecodePlanImage(raw any) (*stationcases.PlanImage, error) {
	data, err := json.Marshal(raw)
	var v stationcases.PlanImage
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&v) != nil || !v.Valid() {
		return nil, errPlanImageChanged
	}
	return &v, nil
}

func (s *Session) currentPlanImage(ctx context.Context, a Attachment) (*stationcases.PlanImage, error) {
	if s.PlanImage == nil || !s.managesCases() || !a.releaseBoard(stationcases.BoardChip(str(obj(a.Row, "info"), "model"))) {
		return nil, errors.New("无法确认当前实板的镜像记录")
	}
	image, err := s.PlanImage(ctx, a)
	if err != nil {
		return nil, err
	}
	if image != nil && !image.Valid() {
		return nil, errPlanImageChanged
	}
	return image, nil
}

// Validate an automatic template against the reported receipt, then apply
// the same ordered suite checks as for an explicit automation reference.
func (o *releaseOptions) bindTemplateImage(plan *CasePlan, coverage Object) bool {
	if o.autoImage != has(coverage, "image") || len(plan.Steps) == 0 {
		return false
	}
	if coverage["image"] != nil {
		image, err := DecodePlanImage(coverage["image"])
		if err != nil || !image.Matches(plan.Steps) {
			return false
		}
		o.verify = image.VerifyStep()
		plan.Steps = slices.Clone(plan.Steps)
		plan.Steps[0].ImageTaskID = ""
	} else if plan.Steps[0].ImageTaskID != "" {
		return false
	}
	if !o.autoImage {
		return true
	}
	if !reflect.DeepEqual(plan.Steps[0], debianGate()) || coverage["verify_case"] != (o.verify != nil) {
		return false
	}
	for _, step := range plan.Steps[1:] {
		if step.Kind == "shell" {
			if !reflect.DeepEqual(&step, o.verify) {
				return false
			}
		} else if step.Kind != "titanx" && step.Kind != "visual" {
			return false
		}
	}
	return o.verify == nil || len(plan.Steps) > 1 && reflect.DeepEqual(plan.Steps[1], *o.verify)
}

// Never interpolate image metadata or a file name into a board command.
const readImageVersion = `awk -F= '$1=="ID" || $1=="VERSION_ID" || $1=="BUILD_ID" || $1=="IMAGE_VERSION" {gsub(/["\047]/,"",$2);print $1 "=" $2}' /etc/os-release && printf 'KERNEL=%s\n' "$(uname -r)"`

func checksVersion(i *stationcases.PlanImage) bool {
	return i != nil && (i.VersionID != "" || i.Kernel != "" || i.BuildID != "" || i.ImageVersion != "")
}

func imageProbe(i *stationcases.PlanImage) string {
	if i != nil && i.SystemDisk != "" {
		return readImageVersion + stationcases.ReadRootDisk + `
printf 'ROOT_DISK=%s\n' "$disk"`
	}
	if checksVersion(i) {
		return readImageVersion
	}
	return ""
}

func (r *planRun) checkImageVersion(i *stationcases.PlanImage, output string) (string, error) {
	want := map[string]string{"VERSION_ID": i.VersionID, "BUILD_ID": i.BuildID, "IMAGE_VERSION": i.ImageVersion, "KERNEL": i.Kernel}
	got := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(strings.ReplaceAll(output, "\r\n", "\n")), "\n") {
		k, v, ok := strings.Cut(line, "=")
		_, duplicate := got[k]
		if _, known := want[k]; !ok || duplicate || !known && k != "ID" && (k != "ROOT_DISK" || i.SystemDisk == "") {
			return "", errors.New("未取得可信的镜像版本信息")
		}
		got[k] = v
	}
	if got["ID"] != "debian" {
		return "", errors.New("当前系统不是 Debian，请核对板卡和镜像")
	}
	r.row["os_id"] = "debian"
	for _, key := range []string{"VERSION_ID", "BUILD_ID", "IMAGE_VERSION", "KERNEL"} {
		if want[key] != "" && want[key] != got[key] {
			return "", errors.New("当前系统与关联镜像的 " + key + " 不符，请核对启动盘和刷机记录")
		}
	}
	if i.SystemDisk != "" {
		want, _, _ := strings.Cut(i.SystemDisk, ":")
		bus := stationcases.RootDiskBus(got["ROOT_DISK"])
		if bus == "" {
			return "", errors.New("无法确认根分区所在的磁盘类型，请核对启动盘")
		}
		r.row["root_disk_bus"] = bus
		if bus != want {
			return "", errors.New("当前根分区在 " + bus + " 上，与刷机记录 " + i.SystemDisk + " 不符，请核对启动盘")
		}
		r.row["image_disk_matched"] = true
	}
	if checksVersion(i) {
		r.row["image_version_matched"] = true
	}
	return "debian", nil
}

// Called under the board lease, before sending even the first ADB command.
func (r *planRun) confirmImage(step CaseStep) (*stationcases.PlanImage, error) {
	image, e := r.session.currentPlanImage(r.ctx, r.board)
	if e != nil {
		return nil, e
	}
	if step.AfterFlash {
		// A completed write on this serial is not sufficient. Match this
		// plan's exact flash child and reviewed inputs. Scope the probe to
		// this one gate: an OTA may intentionally change the next system.
		if image == nil || len(r.report) < 2 || !matchesPreviousWrite(r.report[len(r.report)-2], image) {
			return nil, errors.New("无法核对上一步刷机任务、镜像或系统盘，请查看原刷机记录")
		}
		r.row["image"] = image
		return image, nil
	}
	if image == nil || r.review.image == nil || *image != *r.review.image || image.TaskID != step.ImageTaskID {
		return nil, errPlanImageChanged
	}
	return image, nil
}

func matchesPreviousWrite(row Object, image *stationcases.PlanImage) bool {
	attempts, _ := row["attempts"].([]Object)
	if len(attempts) == 0 || row["kind"] != "flash" || row["state"] != "completed" || row["write_result"] != "completed" {
		return false
	}
	last := attempts[len(attempts)-1]
	return last["channel"] == "flash" && last["task_id"] == image.TaskID && last["status"] == "completed" &&
		image.SystemDisk != "" && row["target_storage"] == image.SystemDisk && obj(row, "image")["sha256"] == image.SHA256 &&
		str(obj(row, "firmware"), "sha256") == image.FirmwareSHA256
}
