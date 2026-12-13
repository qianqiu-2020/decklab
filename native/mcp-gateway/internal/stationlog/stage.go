package stationlog

import (
	"regexp"
	"strings"
)

var (
	bannerTime  = regexp.MustCompile(`^\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:[.,]\d+)?\s+`)
	bannerNoise = regexp.MustCompile(`(?i)fastboot_handle_command|unknown variable|usb_[rt]x_bytes|getvar`)
	bootBanners = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"bootrom", regexp.MustCompile(`^ROM: usb download handler`)},
		{"spl", regexp.MustCompile(`^(U-Boot SPL \d{4}\.|DDR training consume)`)},
		{"uboot-download", regexp.MustCompile(`^U-Boot \d{4}\.\d\d`)},
		{"linux", regexp.MustCompile(`^((\[\s*\d+\.\d+\]\s*)?Linux version \d|\S+ login:\s*$|Welcome to .*Linux)`)},
	}
)

// BootStage recognizes firmware or operating system banners, excluding protocol noise.
func BootStage(line string) string {
	line = strings.TrimLeft(bannerTime.ReplaceAllString(line, ""), "\x00 \t")
	if !bannerNoise.MatchString(line) {
		for _, b := range bootBanners {
			if b.re.MatchString(line) {
				return b.name
			}
		}
	}
	return ""
}
