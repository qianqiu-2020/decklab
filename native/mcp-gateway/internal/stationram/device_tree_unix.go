//go:build linux || darwin

package stationram

import (
	"bytes"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationimage"
)

const (
	K1Model  = "spacemit k1-x MUSE-Pi-Pro board"
	K3Model  = "SpacemiT K3 Pico-ITX"
	k1Bianbu = "6c44685675b9c41c2ce4781604268be32a86c747dea89cb9e82834f7b4bdacf5"
	k1June   = "364508121016d452295105894c493362dac594c5b3f61e162b782f46885d9bed"
	bootArgs = "console=ttyS0,115200 earlycon=sbi acpi=off clk_ignore_unused boot=ramroot noresume systemd.gpt_auto=0 rd.systemd.gpt_auto=0 module_blacklist=usb_storage,uas,nvme,sd_mod,mmc_block,ufshcd,mtdblock,spi_nor"
	k1Async  = "driver_async_probe=spacemit-hdmi-drv,i2c-spacemit-k1x,ri2c-spacemit-k1x,k1xccic,sdhci-spacemit,k1x-dwc-pcie,pxa2xx-uart"
)

var (
	disabledNode = regexp.MustCompile(`(?i)^(?:mmc|sdh|sdhci|sdio|pcie?|ufs(?:hc)?|sata|ahci|spi|qspi|sfc|nand|nor|usb\d*|xhci|ehci|ohci|dwc[23]|dwc[23]-host|block|nvme)(?:[-_@]|$)`)
	dtName       = regexp.MustCompile(`^[A-Za-z0-9_,.+@#-]+$`)
)

func (b *builder) loadTree(dtb string, data []byte) error {
	if b.native == nil {
		return os.WriteFile(dtb, data, 0600)
	}
	// Only a parseable tree can match a board. Other candidates may
	// belong to unrelated hardware and do not reach the edit step.
	b.native.tree, _ = stationimage.ParseBootTree(data)
	return nil
}
func (b *builder) treeProp(dtb, node, prop string) string {
	if b.native != nil {
		if b.native.tree == nil {
			return ""
		}
		return b.native.tree.Text(node, prop)
	}
	data, e := b.read(1<<20, "fdtget", "-d", "", "-t", "s", dtb, node, prop)
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
func (b *builder) matchesTree(dtb, board string) bool {
	model := b.treeProp(dtb, "/", "model")
	compatible := strings.Fields(b.treeProp(dtb, "/", "compatible"))
	if board == K3Model {
		return (model == board || model == "SpacemiT K3 Pico ITX") && slices.Contains(compatible, "spacemit,k3-pico-itx")
	}
	return board == K1Model && model == board && slices.Contains(compatible, "spacemit,k1-x")
}
func (b *builder) chooseTree(root, boot, version, board string) ([]byte, error) {
	var found []byte
	temp := b.p("candidate.dtb")
	for _, item := range [][2]string{{boot, "/spacemit/" + version}, {root, "/usr/lib/modules/" + version + "/dtb/spacemit"}, {root, "/usr/lib/linux-image-" + version + "/spacemit"}} {
		files, e := b.files(item[0], item[1])
		if e != nil {
			return nil, e
		}
		for name, n := range files {
			if !strings.HasSuffix(name, ".dtb") || n <= 0 || n > 1<<20 {
				continue
			}
			data, e := b.ext(item[0], item[1]+"/"+name, n)
			if e != nil || int64(len(data)) != n {
				return nil, errors.New("incomplete device tree")
			}
			if e = b.loadTree(temp, data); e != nil {
				return nil, e
			}
			if b.matchesTree(temp, board) {
				if found != nil && !bytes.Equal(found, data) {
					return nil, errors.New("multiple distinct device trees match this board")
				}
				found = data
			}
		}
	}
	if found == nil {
		return nil, errors.New("no device tree matches this board")
	}
	return found, nil
}
func (b *builder) nodes(dtb, node, option string) ([]string, error) {
	if b.native != nil {
		return b.native.tree.List(node, option == "-p")
	}
	data, e := b.read(1<<20, "fdtget", option, dtb, node)
	if e != nil {
		return nil, e
	}
	return strings.Fields(string(data)), nil
}
func (b *builder) disable(dtb, node string) error {
	if b.native != nil {
		b.native.disabled = append(b.native.disabled, node)
		return b.native.tree.Disable(node)
	}
	_, e := b.read(1<<20, "fdtput", "-t", "s", dtb, node, "status", "disabled")
	if e != nil || b.treeProp(dtb, node, "status") != "disabled" {
		return errors.New("could not disable storage in the RAM device tree")
	}
	return nil
}

// Change only the temporary copy. Preserve pin names and skip all children
// of an already disabled controller.
func (b *builder) disableStorage(dtb string) ([]string, error) {
	todo := []string{"/"}
	var disabled []string
	for i := 0; i < len(todo); i++ {
		if len(todo) > 16384 {
			return nil, errors.New("device tree exceeds traversal limit")
		}
		parent := todo[i]
		names, e := b.nodes(dtb, parent, "-l")
		if e != nil {
			return nil, e
		}
		for _, name := range names {
			if !dtName.MatchString(name) || len(parent)+len(name) > 4096 {
				return nil, errors.New("invalid device tree node")
			}
			label, _, _ := strings.Cut(name, "@")
			if label == "pinctrl" || label == "pinmux" {
				continue
			}
			node := strings.TrimSuffix(parent, "/") + "/" + name
			if disabledNode.MatchString(name) {
				if e = b.disable(dtb, node); e != nil {
					return nil, e
				}
				disabled = append(disabled, node)
			} else {
				todo = append(todo, node)
			}
		}
	}
	if len(disabled) == 0 {
		return nil, errors.New("device tree does not describe expected storage buses")
	}
	slices.Sort(disabled)
	return disabled, nil
}
func (b *builder) k1Tree(dtb, distribution, sum string) (string, []string, error) {
	nodes, e := b.nodes(dtb, "/", "-l")
	if e != nil {
		return "", nil, e
	}
	if slices.Contains(nodes, "chosen") {
		keys, e := b.nodes(dtb, "/chosen", "-p")
		if e != nil {
			return "", nil, e
		}
		for _, k := range keys {
			if k == "bootargs" || strings.HasPrefix(k, "linux,uefi-") {
				if b.native != nil {
					b.native.removed = append(b.native.removed, k)
					e = b.native.tree.RemoveChosen(k)
				} else {
					_, e = b.read(1<<20, "fdtput", "-d", dtb, "/chosen", k)
				}
				if e != nil {
					return "", nil, e
				}
			}
		}
	}
	if distribution != "bianbu" {
		return bootArgs + " swiotlb=65536", nil, nil
	}
	const rcpu = "/soc/rcpu_rproc@0"
	if sum != k1Bianbu && sum != k1June {
		return "", nil, errors.New("this Bianbu image has no verified K1 RAM boot profile")
	}
	if b.treeProp(dtb, rcpu, "compatible") != "spacemit,k1-x-rproc" {
		return "", nil, errors.New("Bianbu K1 RCPU device tree node differs from the verified image")
	}
	var limits []string
	if sum == k1Bianbu {
		if e = b.disable(dtb, rcpu); e != nil {
			return "", nil, e
		}
		limits = []string{"k1-bianbu-rcpu-disabled"}
	} else if b.treeProp(dtb, rcpu, "status") != "okay" {
		return "", nil, errors.New("Bianbu K1 RCPU is not enabled in the verified image")
	}
	return bootArgs + " " + k1Async, limits, nil
}
