package stationflash

import "maps"

// A system disk is inspected in its own plan. A combined image must still
// account for the previously read NOR table. The alternate firmware table
// may fill the unused tail of uboot and may not move another partition.
func SelectionLayout(before, record Document, digest string) bool {
	if digest == "" || before["layout_digest"] != digest {
		return false
	}
	plan := sub(record, "executor_plan")
	if plan["image_type"] != "bundle" {
		if str(sub(record, "execution_profile"), "system_storage") != "" {
			return true
		}
		actual := str(sub(record, "inspection"), "layout_digest")
		if actual == "" {
			actual = str(plan, "layout_digest")
		}
		return actual == digest
	}
	snap := SnapshotInspection(record)
	if snap["layout_digest"] == digest {
		return true
	}
	steps, _ := plan["steps"].([]any)
	if len(steps) != 2 || str(sub(record, "intent"), "firmware_table") == "" {
		return false
	}
	first, _ := steps[0].(Document)
	if sub(sub(first, "result"), "execution_profile")["nor_fill_tail"] != true || !identical(snap["identity"], before["identity"]) {
		return false
	}
	single := func(d Document) Document {
		disks, _ := d["storages"].([]any)
		if len(disks) != 1 {
			return nil
		}
		disk, _ := disks[0].(Document)
		return disk
	}
	old, next := single(before), single(snap)
	previous, _ := old["partitions"].([]any)
	parts, _ := next["partitions"].([]any)
	if len(previous) == 0 || len(parts) != len(previous) {
		return false
	}
	i := len(parts) - 1
	last, _ := parts[i].(Document)
	prior, _ := previous[i].(Document)
	size, offset, capacity := count64(last["size"]), count64(last["offset"]), count64(next["size"])
	if last["name"] != "uboot" || size <= 0 || offset < 0 || size > capacity || offset != capacity-size || size < count64(prior["size"]) {
		return false
	}
	tail := maps.Clone(last)
	tail["size"] = prior["size"]
	replacement := maps.Clone(next)
	replacement["partitions"] = append(parts[:i:i], tail)
	return identical(old, replacement)
}
