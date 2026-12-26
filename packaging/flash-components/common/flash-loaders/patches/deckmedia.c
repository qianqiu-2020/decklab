// SPDX-License-Identifier: GPL-2.0+
/*
 * Removable media in the volatile download loader. Never resolve "the first
 * disk" or use a global current device. Only an SD card in the SD socket and
 * USB mass storage on separate K3 host controllers are eligible. No eMMC,
 * UFS, NVMe, SPI, filesystem mounts, environment saves or reboot here.
 */
#include <common.h>
#include <blk.h>
#include <command.h>
#include <dm.h>
#include <dm/read.h>
#include <env.h>
#include <fastboot-internal.h>
#include <memalign.h>
#include <mmc.h>
#include <u-boot/sha256.h>
#include <usb.h>

#define MEDIA_CHUNK (8 * 1024 * 1024 / 512)

static void hex_digest(sha256_context *ctx, char *out)
{
	u8 sum[SHA256_SUM_LEN];
	int i;

	sha256_finish(ctx, sum);
	for (i = 0; i < SHA256_SUM_LEN; i++)
		sprintf(out + 2 * i, "%02x", sum[i]);
}

/* The descriptor belongs to the slot, not necessarily the inserted card.
 * CMD10 reads the live CID in standby state. Restore transfer state before
 * doing any I/O. A missing response or a changed card invalidates this
 * operation, even if a replacement has exactly the same capacity. */
static bool sd_same_card(struct mmc *card)
{
	struct mmc_cmd cmd = { .cmdidx = MMC_CMD_SELECT_CARD,
			       .resp_type = MMC_RSP_NONE };
	bool same;

	if (mmc_host_is_spi(card) || !card->rca ||
	    mmc_send_cmd(card, &cmd, NULL))
		return false;
	cmd.cmdidx = MMC_CMD_SEND_CID;
	cmd.cmdarg = card->rca << 16;
	cmd.resp_type = MMC_RSP_R2;
	same = !mmc_send_cmd(card, &cmd, NULL) &&
		!memcmp(cmd.response, card->cid, sizeof(card->cid));
	cmd.cmdidx = MMC_CMD_SELECT_CARD;
	cmd.resp_type = MMC_RSP_R1;
	return !mmc_send_cmd(card, &cmd, NULL) &&
	       !(cmd.response[0] & MMC_STATUS_MASK) && same;
}

static struct blk_desc *sd_disk(sha256_context *ctx, bool rescan)
{
	struct mmc *card = find_mmc_device(0);
	struct blk_desc *disk;

	if (!card || !card->dev || dev_read_addr(card->dev) != 0xd4280000 ||
	    mmc_getcd(card) == 0)
		return NULL;
	if (rescan)
		card->has_init = 0;
	if (mmc_init(card) || !IS_SD(card) || mmc_getwp(card) > 0 ||
	    (!rescan && !sd_same_card(card)) ||
	    !(card->cid[0] | card->cid[1] | card->cid[2] | card->cid[3]))
		return NULL;
	disk = mmc_get_blk_desc(card);
	if (!disk || disk->if_type != IF_TYPE_MMC || disk->devnum != 0 ||
	    disk->hwpart || card->capacity_user != (u64)disk->lba * 512)
		return NULL;
	sha256_update(ctx, (const u8 *)card->cid, sizeof(card->cid));
	return disk;
}

#ifdef CONFIG_TARGET_SPACEMIT_K3
static bool usb_scanned;

static bool start_hosts(void)
{
	struct uclass *uc;
	struct udevice *bus;
	const char *mode;
	fdt_addr_t addr;
	extern bool usb_started;

	if (usb_scanned)
		return usb_started;
	if (usb_started || uclass_get(UCLASS_USB, &uc))
		return false;
	/* Fail closed if any host could alias the download port (0xcad00000).
	 * Use the host uclass only. Do not start keyboards or reset USB. */
	uclass_foreach_dev(bus, uc) {
		mode = dev_read_string(bus, "dr_mode");
		addr = dev_read_addr(bus);
		if (!mode || strcmp(mode, "host") ||
		    (addr != 0x81400000 && addr != 0x81700000 &&
		     addr != 0x81a00000 && addr != 0xc0a00000))
			return false;
	}
	if (usb_init())
		return false;
	usb_scanned = true;
	return true;
}

/* A port number is not an identity. Reject indistinguishable sticks even
 * when one of them has a different capacity. The cached string holds the
 * first 31 bytes; err on the side of a collision for longer serials. */
static bool usb_unique_serial(struct usb_device *dev, const char *serial, int n)
{
	bool identified = false;
	int i;

	for (i = 0; i < n; i++) {
		/* usb_string substitutes '?' for unrepresentable characters. */
		if (serial[i] < ' ' || serial[i] > '~' || serial[i] == '?')
			return false;
		if (serial[i] != '0' && serial[i] != ' ')
			identified = true;
	}
	if (!identified)
		return false;
	for (i = 0; i < USB_MAX_STOR_DEV; i++) {
		struct blk_desc *other = blk_get_devnum_by_type(IF_TYPE_USB, i);
		struct usb_device *peer;

		if (!other || !other->bdev || !dev_get_parent(other->bdev))
			continue;
		peer = dev_get_parent_priv(dev_get_parent(other->bdev));
		if (peer && peer != dev &&
		    !strncmp(serial, peer->serial, sizeof(peer->serial) - 1))
			return false;
	}
	return true;
}

static struct blk_desc *usb_disk(sha256_context *ctx, int index)
{
	struct blk_desc *disk;
	struct usb_device *dev;
	ALLOC_CACHE_ALIGN_BUFFER(struct usb_device_descriptor, live, 1);
	char serial[128] = {};
	int n;

	if (!usb_scanned || index < 0 || index >= USB_MAX_STOR_DEV)
		return NULL;
	disk = blk_get_devnum_by_type(IF_TYPE_USB, index);
	if (!disk || disk->if_type != IF_TYPE_USB || disk->devnum != index ||
	    !disk->bdev || !dev_get_parent(disk->bdev) ||
	    disk->lun || disk->type != 0)
		return NULL;
	dev = dev_get_parent_priv(dev_get_parent(disk->bdev));
	if (!dev || !dev->descriptor.iSerialNumber)
		return NULL;
	/* A removed device must not survive as a cached block descriptor.
	 * Require a live device descriptor and stable, nonempty serial. */
	n = usb_control_msg(dev, usb_rcvctrlpipe(dev, 0), USB_REQ_GET_DESCRIPTOR,
			    USB_DIR_IN, USB_DT_DEVICE << 8, 0, live,
			    sizeof(*live), 1000);
	if (n != sizeof(*live) || memcmp(live, &dev->descriptor, sizeof(*live)))
		return NULL;
	n = usb_string(dev, live->iSerialNumber, serial, sizeof(serial));
	if (n <= 0 || n >= sizeof(serial) ||
	    strncmp(serial, dev->serial, sizeof(dev->serial) - 1) ||
	    !usb_unique_serial(dev, serial, n))
		return NULL;
	sha256_update(ctx, (const u8 *)live, sizeof(*live));
	sha256_update(ctx, (const u8 *)serial, n);
	return disk;
}
#endif

static struct blk_desc *lookup(const char *id, bool rescan, char *token)
{
	struct blk_desc *disk = NULL;
	sha256_context ctx;

	sha256_starts(&ctx);
	if (!strcmp(id, "sd")) {
		sha256_update(&ctx, (const u8 *)"sd", 2);
		disk = sd_disk(&ctx, rescan);
	}
#ifdef CONFIG_TARGET_SPACEMIT_K3
	else if (!strncmp(id, "usb", 3) && strlen(id) == 4) {
		sha256_update(&ctx, (const u8 *)"usb", 3);
		disk = usb_disk(&ctx, id[3] - '0');
	}
#endif
	if (!disk || disk->blksz != 512 || disk->lba < 131072 ||
	    disk->lba >= 0xffffffffUL)
		return NULL;
	sha256_update(&ctx, (const u8 *)&disk->lba, sizeof(disk->lba));
	hex_digest(&ctx, token);
	return disk;
}

#ifdef CONFIG_TARGET_SPACEMIT_K3
/* The physical stick may be one of several devices of the same capacity.
 * Show only the product ID pair and, when long enough to mask, the last
 * four ASCII letters/digits of the verified serial. Neither is an ID for
 * writing. Omit the suffix if USB may have truncated the cached string. */
static void usb_hint(const struct usb_device *dev, char out[16])
{
	unsigned int i, n = 0;

	snprintf(out, 16, "%04x:%04x", (unsigned int)dev->descriptor.idVendor,
		 (unsigned int)dev->descriptor.idProduct);
	while (n < sizeof(dev->serial) && dev->serial[n])
		n++;
	if (n < 8 || n >= sizeof(dev->serial) - 1)
		return;
	for (i = n - 4; i < n; i++) {
		char c = dev->serial[i];

		if (!(c >= '0' && c <= '9') && !(c >= 'A' && c <= 'Z') &&
		    !(c >= 'a' && c <= 'z'))
			return;
	}
	out[9] = '/';
	memcpy(out + 10, dev->serial + n - 4, 4);
	out[14] = '\0';
}
#endif

static int report(const char *id)
{
	char token[65];
	struct blk_desc *disk = lookup(id, true, token);

	if (!disk)
		return 0;
#ifdef CONFIG_TARGET_SPACEMIT_K3
	if (disk->if_type == IF_TYPE_USB) {
		char hint[16];

		usb_hint(dev_get_parent_priv(dev_get_parent(disk->bdev)), hint);
		printf("DL_MEDIA %s %llu %s %s\n", id,
		       (unsigned long long)disk->lba, token, hint);
		return 1;
	}
#endif
	printf("DL_MEDIA %s %llu %s\n", id, (unsigned long long)disk->lba, token);
	return 1;
}

static int do_deckmedia(struct cmd_tbl *cmdtp, int flag, int argc,
			char *const argv[])
{
	struct blk_desc *disk;
	sha256_context ctx;
	char token[65];
	ulong start, count;

	if (argc == 2 && !strcmp(argv[1], "scan")) {
		int found = report("sd");
#ifdef CONFIG_TARGET_SPACEMIT_K3
		int i;
		char id[12];

		if (start_hosts()) {
			for (i = 0; i < USB_MAX_STOR_DEV; ++i) {
				sprintf(id, "usb%d", i);
				found += report(id);
			}
		}
#endif
		printf("DL_END 1 %d\n", found);
		return CMD_RET_SUCCESS;
	}
	if (argc != 6 || (strcmp(argv[1], "write") && strcmp(argv[1], "hash")) ||
	    strict_strtoul(argv[4], 16, &start) ||
	    strict_strtoul(argv[5], 16, &count) || !count || count > MEDIA_CHUNK ||
	    (ulong)fastboot_buf_addr != CONFIG_FASTBOOT_BUF_ADDR ||
	    fastboot_buf_size < count * 512)
		return CMD_RET_FAILURE;
	disk = lookup(argv[2], false, token);
	if (!disk || strcmp(token, argv[3]) || start >= disk->lba ||
	    count > disk->lba - start)
		return CMD_RET_FAILURE;
	if (!strcmp(argv[1], "write")) {
		if (env_get_hex("filesize", 0) != count * 512 ||
		    blk_dwrite(disk, start, count, fastboot_buf_addr) != count)
			return CMD_RET_FAILURE;
		return CMD_RET_SUCCESS;
	}
	blkcache_invalidate(disk->if_type, disk->devnum);
	if (blk_dread(disk, start, count, fastboot_buf_addr) != count)
		return CMD_RET_FAILURE;
	sha256_starts(&ctx);
	sha256_update(&ctx, fastboot_buf_addr, count * 512);
	hex_digest(&ctx, token);
	printf("DL_HASH %lx %lx %s\n", start, count, token);
	return CMD_RET_SUCCESS;
}

U_BOOT_CMD(deckmedia, 6, 0, do_deckmedia, "removable media only",
	   "scan | write|hash <sd|usbN> <token> <lba> <sectors>");
