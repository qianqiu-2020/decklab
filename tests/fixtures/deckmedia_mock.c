/* Test the packaged U-Boot command itself with a memory-only block layer. */
#include <assert.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#define OPENSSL_SUPPRESS_DEPRECATED
#include <openssl/sha.h>

typedef unsigned char u8;
typedef unsigned long ulong;
typedef uint64_t u64;
typedef uint64_t fdt_addr_t;
typedef SHA256_CTX sha256_context;
#define sha256_starts SHA256_Init
#define sha256_update SHA256_Update
#define sha256_finish(ctx, out) SHA256_Final(out, ctx)
#define SHA256_SUM_LEN 32
#define U_BOOT_CMD(...)
#define CMD_RET_SUCCESS 0
#define CMD_RET_FAILURE 1
#define CONFIG_FASTBOOT_BUF_ADDR ((ulong)buffer)
#define ALLOC_CACHE_ALIGN_BUFFER(type, name, n) type name[n]
#define IF_TYPE_MMC 0
#define IF_TYPE_USB 1
#define MMC_CMD_SELECT_CARD 7
#define MMC_CMD_SEND_CID 10
#define MMC_RSP_NONE 0
#define MMC_RSP_R1 1
#define MMC_RSP_R2 2
#define MMC_STATUS_MASK (~0x0206BF7F)
#define IS_SD(c) ((c)->sd)
#define mmc_host_is_spi(c) 0
#define dev_read_addr(d) ((d)->addr)

struct cmd_tbl { int unused; };
struct udevice { fdt_addr_t addr; };
struct blk_desc {
	unsigned int lba, blksz;
	int devnum, if_type, hwpart, lun, type;
	struct udevice *bdev;
};
struct mmc {
	struct udevice *dev;
	uint32_t cid[4], rca;
	int sd, has_init;
	u64 capacity_user;
};
struct mmc_cmd { uint32_t cmdidx, cmdarg, resp_type, response[4]; };
static struct udevice socket0 = { 0xd4280000 };
static struct mmc card = { &socket0, {42}, 3, 1, 1, 131072UL * 512 };
static struct blk_desc sd = { .lba = 131072, .blksz = 512, .if_type = IF_TYPE_MMC };
static bool present = true, wp, swapped, short_io;
static size_t writes, reads, invalidations;
static u8 buffer[8 * 1024 * 1024];
static u8 *fastboot_buf_addr = buffer;
static ulong fastboot_buf_size = sizeof(buffer), downloaded = 512;
static ulong env_get_hex(const char *k, ulong d) { assert(!strcmp(k, "filesize")); return downloaded; }
static struct mmc *find_mmc_device(int n) { assert(n == 0); return &card; }
static int mmc_init(struct mmc *m) { m->has_init = 1; return 0; }
static int mmc_getcd(struct mmc *m) { return present; }
static int mmc_getwp(struct mmc *m) { return wp; }
static struct blk_desc *mmc_get_blk_desc(struct mmc *m) { return &sd; }
static int mmc_send_cmd(struct mmc *m, struct mmc_cmd *cmd, void *data)
{
	if (cmd->cmdidx == MMC_CMD_SEND_CID) {
		assert(cmd->cmdarg == m->rca << 16 && cmd->resp_type == MMC_RSP_R2);
		memcpy(cmd->response, m->cid, sizeof(m->cid));
		if (swapped)
			cmd->response[3] ^= 1;
	} else {
		assert(cmd->cmdidx == MMC_CMD_SELECT_CARD);
		assert(cmd->cmdarg == 0 || cmd->cmdarg == m->rca << 16);
		cmd->response[0] = 0;
	}
	return 0;
}
static int strict_strtoul(const char *s, int base, ulong *v)
{
	char *e;
	*v = strtoul(s, &e, base);
	return !s[0] || *e;
}
static ulong blk_dwrite(struct blk_desc *d, ulong start, ulong count, void *data)
{
	assert(d->if_type == IF_TYPE_USB || (d == &sd && card.sd && present && !wp));
	assert(start + count <= d->lba && data == buffer);
	writes++;
	return short_io ? count - 1 : count;
}
static void blkcache_invalidate(int type, int id) { invalidations++; }
static ulong blk_dread(struct blk_desc *d, ulong start, ulong count, void *data)
{
	assert(data == buffer && start + count <= d->lba && ++reads == invalidations);
	return short_io ? count - 1 : count;
}

#ifdef CONFIG_TARGET_SPACEMIT_K3
#define USB_MAX_STOR_DEV 7
#define UCLASS_USB 1
#define USB_REQ_GET_DESCRIPTOR 6
#define USB_DIR_IN 128
#define USB_DT_DEVICE 1
#define uclass_foreach_dev(dev, uc) for ((dev) = &host; (dev); (dev) = NULL)
#define dev_read_string(dev, key) dr_mode
#define usb_rcvctrlpipe(dev, i) 0
#define dev_get_parent(d) (d)
#define dev_get_parent_priv(d) ((d) == &host2 ? &drive2 : &drive)
struct uclass { int ignored; };
struct usb_device_descriptor { int iSerialNumber, idVendor, idProduct; };
struct usb_device { struct usb_device_descriptor descriptor; char serial[32]; };
static struct usb_device drive = { { 2, 0x1209, 0x7abc }, "private-9Ab1" };
static struct udevice host = { 0x81400000 }, host2 = { 0x81700000 };
static struct usb_device drive2 = { { 2, 0x1209, 0x7abd }, "drive-B" };
static bool two_drives;
static struct blk_desc stick2 = { .lba = 131072, .blksz = 512, .devnum = 2,
				    .if_type = IF_TYPE_USB, .bdev = &host2 };
static struct blk_desc stick = { .lba = 262144, .blksz = 512, .devnum = 1,
				  .if_type = IF_TYPE_USB, .bdev = &host };
static const char *dr_mode = "host", *live_serial = "private-9Ab1";
bool usb_started;
static int uclass_get(int type, struct uclass **uc) { return 0; }
static int usb_init(void) { usb_started = true; return 0; }
static struct blk_desc *blk_get_devnum_by_type(int type, int i)
{
	assert(type == IF_TYPE_USB);
	return i == stick.devnum ? &stick : (two_drives && i == 2 ? &stick2 : NULL);
}
static int usb_control_msg(struct usb_device *dev, int pipe, int req, int dir,
			int type, int n, void *dst, int size, int timeout)
{
	if (!present)
		return -1;
	memcpy(dst, &dev->descriptor, size);
	return size;
}
static int usb_string(struct usb_device *d, int i, char *s, int len)
{
	return snprintf(s, len, "%s", live_serial);
}
#endif

#include "deckmedia.c"

static int action(char *op, char *slot, char *token, char *at, char *n)
{
	char *args[] = { "deckmedia", op, slot, token, at, n };
	return do_deckmedia(NULL, 0, 6, args);
}

int main(void)
{
	char token[65];
	char *scan[] = { "deckmedia", "scan" };
#ifdef CONFIG_TARGET_SPACEMIT_K3
	host.addr = 0xcad00000;
	assert(!start_hosts() && !usb_started);
	host.addr = 0x81400000;
	dr_mode = "peripheral";
	assert(!start_hosts() && !usb_started);
	dr_mode = "host";
#endif
	assert(do_deckmedia(NULL, 0, 2, scan) == 0);
	assert(lookup("sd", true, token) == &sd);
	assert(action("write", "sd", token, "1ffff", "1") == 0);
	assert(action("hash", "sd", token, "1ffff", "1") == 0);
	assert(reads == 1 && writes == 1);
	assert(action("write", "sd", token, "20000", "1"));
	assert(action("write", "sd", token, "1ffff", "2"));
	assert(action("write", "sd", token, "0", "0"));
	assert(action("write", "sd", token, "0", "4001"));
	assert(action("write", "sd", token, "0", "2"));
	assert(action("write", "sd", "wrong-id", "0", "1"));
	assert(action("write", "mmc2", token, "0", "1"));
	assert(action("write", "nvme", token, "0", "1"));
	assert(action("write", "sd", token, "0?", "1"));
	wp = true;
	assert(action("write", "sd", token, "0", "1"));
	wp = false;
	swapped = true;
	assert(action("write", "sd", token, "0", "1"));
	swapped = false;
	present = false;
	assert(action("write", "sd", token, "0", "1"));
	present = true;
	card.sd = 0;
	assert(action("write", "sd", token, "0", "1"));
	card.sd = 1;
	socket0.addr = 0xd4281000;
	assert(action("write", "sd", token, "0", "1"));
	socket0.addr = 0xd4280000;
	sd.blksz = 4096;
	assert(action("write", "sd", token, "0", "1"));
	sd.blksz = 512;
	assert(writes == 1);
	short_io = true;
	assert(action("hash", "sd", token, "0", "1"));
	assert(action("write", "sd", token, "0", "1"));
	short_io = false;
	assert(writes == 2 && reads == 2);
#ifdef CONFIG_TARGET_SPACEMIT_K3
	char moved[65], hint[16];
	struct usb_device display = drive;

	usb_hint(&display, hint);
	assert(!strcmp(hint, "1209:7abc/9Ab1"));
	strcpy(display.serial, "ab1234");
	usb_hint(&display, hint);
	assert(!strcmp(hint, "1209:7abc"));
	strcpy(display.serial, "long-but/123");
	usb_hint(&display, hint);
	assert(!strcmp(hint, "1209:7abc"));
	memset(display.serial, 'A', sizeof(display.serial));
	display.serial[31] = 0;
	usb_hint(&display, hint);
	assert(!strcmp(hint, "1209:7abc"));
	assert(lookup("usb1", true, token) == &stick);
	stick.devnum = 4;
	assert(lookup("usb4", true, moved) == &stick);
	assert(!strcmp(token, moved));
	assert(action("write", "usb1", token, "0", "1"));
	stick.devnum = 1;
	two_drives = true;
	assert(lookup("usb1", true, token) == &stick);
	strcpy(drive2.serial, drive.serial);
	assert(!lookup("usb1", true, moved));
	assert(action("write", "usb1", token, "0", "1"));
	two_drives = false;
	const char *bad[] = { "   ", "0 00", "a?b", "abc\n", "abc\177" };
	for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++) {
		live_serial = bad[i];
		strcpy(drive.serial, live_serial);
		assert(!lookup("usb1", true, moved));
	}
	live_serial = "private-9Ab1";
	strcpy(drive.serial, live_serial);
	assert(!action("write", "usb1", token, "0", "1"));
	assert(!action("hash", "usb1", token, "0", "1"));
	live_serial = "drive-B";
	assert(action("write", "usb1", token, "0", "1"));
	live_serial = "private-9Ab1";
	stick.lun = 1;
	assert(action("write", "usb1", token, "0", "1"));
	stick.lun = 0;
	present = false;
	assert(action("write", "usb1", token, "0", "1"));
	present = true;
	drive.descriptor.iSerialNumber = 0;
	assert(action("write", "usb1", token, "0", "1"));
	assert(writes == 3 && reads == 3);
#else
	assert(action("write", "usb1", token, "0", "1"));
	assert(writes == 2);
#endif
	return 0;
}
