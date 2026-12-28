// Standalone fixture implementing just the libusb calls used by the executor.
// All transfers terminate in memory. No USB framework or libusb is linked.
#include <assert.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

struct endpoint {
    uint8_t length, type, address, attributes;
    uint16_t max_packet;
    uint8_t interval, refresh, sync;
    const void *extra;
    int extra_length;
};
struct setting {
    uint8_t length, type, number, alt, count, cls, sub, protocol, name;
    const struct endpoint *endpoints;
    const void *extra;
    int extra_length;
};
struct interface { const struct setting *settings; int count; };
struct config {
    uint8_t length, type;
    uint16_t size;
    uint8_t count, value, name, attributes, power;
    const struct interface *interfaces;
    const void *extra;
    int extra_length;
};
struct descriptor {
    uint8_t length, type;
    uint16_t usb;
    uint8_t cls, sub, protocol, packet;
    uint16_t vid, pid, version;
    uint8_t manufacturer, product, serial, configs;
};
struct device { int id; };
static struct device k3 = {1}, k1 = {2}, other = {3}, swapped = {4};
static struct device *devices[] = {&other, &k3, &k1, NULL};
static struct endpoint pipes[] = {
    {.address=0x82, .attributes=3}, {.address=0x03, .attributes=2}, {.address=0x84, .attributes=2}
};
static struct setting settings[] = {
    {.number=0, .cls=3}, {.number=5, .count=3, .cls=255, .sub=0x42, .protocol=3, .endpoints=pipes}
};
static const struct interface interfaces[] = {{settings, 1}, {settings+1, 1}};
static const struct config fastboot = {.count=2, .value=1, .interfaces=interfaces};
static const struct config unrelated = {.count=1, .value=1, .interfaces=interfaces};
// Unconfigured ROM: no USB string, interface zero, just bulk IN and OUT.
static const struct endpoint rom_pipes[] = {
    {.address=0x81, .attributes=2}, {.address=0x02, .attributes=2}
};
static const struct setting rom_setting = {
    .count=2, .cls=255, .sub=0x42, .protocol=3, .endpoints=rom_pipes
};
static const struct interface rom_interface = {&rom_setting, 1};
static const struct config rom_config = {.count=1, .value=1, .interfaces=&rom_interface};
static struct device *claimed;
static int open_count, lists, configs, next_stage, contexts;
static unsigned remaining;
static char reply[66];

static int mode(const char *name) {
    const char *value = getenv("MACUSB_FIXTURE_CASE");
    return value && !strcmp(value, name);
}
static int rom(struct device *dev) {
    const char *value = getenv("MACUSB_FIXTURE_CASE");
    return dev == &k3 && value && !strncmp(value, "rom-", 4);
}
static int high_speed(void) {
    return mode("usb2") || mode("speed-reject");
}
// The station launches a fresh executor per request and filters its environment.
// Only share the handoff and command trace inside its private test directory.
static char station_log[4096];
static int corrupt, use_k1, with_nor, acknowledge_reboot, ram_loader, uppercase_k3;
static const char *k1_flash_eeprom;
static void fixture_stage(int update) {
    const char *temp = getenv("TMPDIR");
    if (!temp) return;
    char path[4096];
    snprintf(path, sizeof(path), "%s/fixture-stage", temp);
    FILE *stage = fopen(path, update ? "r+" : "r");
    if (!stage) return;
    if (update) {
        assert(fputc('2', stage)=='2');
    } else {
        if (fgetc(stage)=='2') next_stage=2;
        use_k1=fgetc(stage)=='1';
        corrupt=fgetc(stage)=='!';
        with_nor=fgetc(stage)=='n';
        acknowledge_reboot=fgetc(stage)=='r';
        int loader=fgetc(stage);
        ram_loader=loader=='m';
        uppercase_k3=loader=='u';
        k1_flash_eeprom=!use_k1 ? NULL : loader=='b' ? "board.tlv" : loader=='x' ? "other.tlv" : NULL;
        snprintf(station_log, sizeof(station_log), "%s/fixture-journal", temp);
    }
    assert(fclose(stage)==0);
}

static void trace(const char *line) {
    const char *path = getenv("MACUSB_FIXTURE_LOG");
    if (!path) path=station_log;
    if (!*path) return;
    FILE *out = fopen(path, "a");
    assert(out);
    fprintf(out, "%s\n", line);
    assert(fclose(out) == 0);
}

int libusb_init(void **ctx) {
    if (!next_stage) fixture_stage(0);
    contexts++;
    trace("fixture-init");
    *ctx = devices;
    return 0;
}
void libusb_exit(void *ctx) {
    assert(ctx == devices && contexts && !lists && !configs);
    if (!--contexts) assert(!claimed && !open_count);
    trace("fixture-exit");
}
long libusb_get_device_list(void *ctx, struct device ***list) {
    assert(ctx == devices);
    if (mode("list-failed")) return -1;
    *list = devices;
    lists++;
    return mode("empty") ? 0 : 3;
}
void libusb_free_device_list(struct device **list, int unref) {
    assert(list == devices && unref == 1 && lists == 1);
    lists--;
}
static int stage_for(struct device *dev) {
    return dev == (use_k1 ? &k1 : &k3) ? next_stage : 0;
}
int libusb_get_device_descriptor(struct device *dev, struct descriptor *desc) {
    *desc = (struct descriptor){.length=18, .vid=0x361c,
        .pid=(dev == &k1 ? (stage_for(dev) ? 0x1004 : 0x1002) : (stage_for(dev) ? 0x1003 : 0x1001)), .serial=3, .configs=1};
    if (rom(dev)) {
        desc->serial=0;
        if (mode("rom-multiple")) desc->configs=2;
        if (mode("rom-unrelated")) desc->vid=0x1234;
    }
    return 0;
}
int libusb_get_active_config_descriptor(struct device *dev, const struct config **out) {
    if (rom(dev)) {
        if (mode("rom-denied")) return -3;
        if (dev != claimed || mode("rom-inactive")) return -5;
        *out = mode("rom-changed") ? &fastboot : &rom_config;
        configs++;
        return 0;
    }
    *out = dev == &other ? &unrelated : &fastboot;
    if (mode("no-bulk-in")) pipes[2].attributes=3;
    if (mode("duplicate-in")) pipes[0].attributes=2;
    if (mode("alternate")) settings[1].alt=1;
    configs++;
    return 0;
}
int libusb_get_config_descriptor(struct device *dev, uint8_t index, const struct config **out) {
    assert(rom(dev) && index == 0 && !mode("rom-multiple") && !mode("rom-unrelated") && !mode("rom-denied"));
    if (mode("rom-missing")) return -5;
    *out = mode("rom-wrong-interface") ? &unrelated : &rom_config;
    configs++;
    trace("rom-descriptor");
    return 0;
}
void libusb_free_config_descriptor(const struct config *config) {
    assert(config && configs==1);
    configs--;
}
uint8_t libusb_get_bus_number(struct device *dev) {
    if (dev == &k3 && stage_for(dev) == 2 && !high_speed()) return 9;
    return dev == &k1 && !mode("duplicate") ? 255 : 0;
}
int libusb_get_port_numbers(struct device *dev, uint8_t *ports, int cap) {
    assert(cap >= 2);
    if (mode("no-port")) return -8;
    if (mode("no-hop")) return 0;
    if (dev == &k1 && !mode("duplicate")) { ports[0]=4; return 1; }
    ports[0]=2;
    ports[1]=dev == &swapped && mode("swap-port") ? 4 : 3;
    return 2;
}
uint8_t libusb_get_device_address(struct device *dev) {
    if (mode("invalid-address")) return 0;
    return dev == &swapped && mode("swap-address") ? 8 : 7;
}
unsigned long libusb_get_session_data(struct device *dev) {
    if (mode("no-session")) return 0;
    if (dev == &k1) return mode("replug-k1") ? 11 : 0xfedcba9876543210UL + stage_for(dev);
    if (dev == &swapped && mode("swap-session")) return 12;
    // The isolated collector gives its subprocesses a private TMPDIR.
    const char *temp = getenv("TMPDIR");
    if (temp) {
        char path[4096];
        snprintf(path, sizeof(path), "%s/fixture-replug", temp);
        FILE *flag = fopen(path, "r");
        if (flag) { fclose(flag); return 11 + stage_for(dev); }
    }
    return mode("replug") ? 11 : 10 + stage_for(dev);
}
int libusb_get_device_speed(struct device *dev) { return dev == &k1 || high_speed() ? 3 : 4; }
int libusb_open(struct device *dev, struct device **handle) {
    assert(dev != &other && lists == 1);
    if (rom(dev)) trace("open-rom");
    if (mode("denied")) return -3;
    open_count++;
    *handle=dev;
    return 0;
}
struct device *libusb_get_device(struct device *handle) {
    return handle == &k3 && (mode("swap-port") || mode("swap-address") || mode("swap-session") ||
                             mode("swap-serial")) ? &swapped : handle;
}
void libusb_close(struct device *handle) {
    // The loader may enumerate again before releasing its active interface.
    assert(open_count > 0 && (handle != claimed || open_count == 2));
    open_count--;
}
int libusb_get_string_descriptor_ascii(struct device *handle, uint8_t index, char *buf, int len) {
    assert(index == 3);
    return snprintf(buf, len, "%s", handle == &k1 ? "TEST-K1-001" :
                    mode("swap-serial") ? "OTHER-BOARD" : "TEST-K3-001");
}
int libusb_claim_interface(struct device *handle, int index) {
    assert(!claimed && index == (rom(handle) ? 0 : 5) && handle != &other);
    if (mode("busy")) return -6;
    claimed=handle;
    trace(handle == &k1 ? "claim-k1" : "claim-k3");
    return 0;
}
int libusb_release_interface(struct device *handle, int index) {
    assert(claimed == handle && index == (rom(handle) ? 0 : 5));
    trace("release");
    claimed=NULL;
    return 0;
}

// Simulate one 8 MiB system disk with a resized rootfs. Only the two GPT
// prefixes and the actual payload are needed. No command is executed.
static const char *console;
static int upload_ready;
static unsigned char nonce[32];
static unsigned upload_size;
static unsigned char upload_data[8 << 20];
static unsigned upload_offset;
static int new_layout, written;
static unsigned char rootfs[0x154000]; // 0xaa0 sectors at LBA 0x800
static unsigned staged, read_begin, read_size;

static int read_fixture(const char *name, unsigned char *data, unsigned size) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/%s", getenv("TMPDIR"), name);
    FILE *input = fopen(path, "rb");
    if (!input) return 0;
    int ok=fread(data, 1, size, input)==size;
    fclose(input);
    return ok;
}

static void load_fixture(const char *name, unsigned size) {
    assert(size <= sizeof(upload_data));
    assert(read_fixture(name, upload_data, size));
    upload_size=size;
}

// Only accept the single-serial ONIE fixture generated by loader_identity.
// Read it afresh, independently of the unchanged USB serial number.
static void k1_board_serial(void) {
    unsigned char raw[256];
    strcpy(reply, "FAILInvalid board EEPROM serial");
    if (!read_fixture(k1_flash_eeprom, raw, sizeof(raw)) ||
        memcmp(raw, "TlvInfo\0\1\0", 10) || raw[11]!=0x23) return;
    unsigned n=raw[12];
    if (n<6 || n>50 || raw[10]!=n+8 || raw[13+n]!=0xfe || raw[14+n]!=4) return;
    for (unsigned i=0; i<n; i++) if (raw[13+i]<0x21 || raw[13+i]>0x7e) return;
    uint32_t crc=UINT32_MAX;
    for (unsigned i=0; i<n+15; i++) {
        crc^=raw[i];
        for (int bit=0; bit<8; bit++) crc=(crc>>1)^((crc&1) ? 0xedb88320U : 0);
    }
    for (unsigned i=0; i<4; i++) if (raw[n+15+i]!=(unsigned char)(~crc>>(24-8*i))) return;
    snprintf(reply, sizeof(reply), "OKAY%.*s", (int)n, (char *)raw+13);
}

// Console replies simulate the two loaders. No command string is evaluated.
#define CONSOLE(s) "UCmd:echo SERIALD_BEGIN && " s " && echo SERIALD_END"
#define ANSWER(s) "SERIALD_BEGIN\n" s "SERIALD_END\n"
struct response { const char *command, *text; };
static const struct response k3_responses[] = {
    {CONSOLE("env print fdtcontroladdr"), ANSWER("fdtcontroladdr=180000000\n")},
    {CONSOLE("i2c dev 1 && i2c read 50 0.1 100 140100000"), ANSWER("")},
    {CONSOLE("nvme scan"), ANSWER("")}, {CONSOLE("ufs init"), ANSWER("")},
    {CONSOLE("scsi scan"), ANSWER("")}, {CONSOLE("scsi read 140100000 0 800"), ANSWER("")},
    {CONSOLE("scsi device 0"), ANSWER("Capacity: 8 MB (16384 x 512)\n")},
};
static const struct response k1_responses[] = {
    {CONSOLE("i2c bus"), ANSWER("Bus 1: i2c\n  50: eeprom@50, offset len 1, flags 0\n")},
    {CONSOLE("nvme scan"), ANSWER("")},
    {CONSOLE("tlv_eeprom read"), ANSWER("")},
    {CONSOLE("tlv_eeprom"), ANSWER("Product Name 0x21 16 k1-x_MUSE-Pi-Pro\n"
                                   "Serial Number 0x23 11 test-k1-001\nChecksum is valid.\n")},
    {CONSOLE("mtd list"), ANSWER("* test-nor\ntype: NOR flash\nblock size: 0x1000 bytes\n"
                                 "- 0x0-0x400000 : \"test-nor\"\n- 0x70000-0xa0000 : \"opensbi\"\n")},
    {CONSOLE("mmc list"), ANSWER("fixture: 2 (eMMC)\n")},
    {CONSOLE("mmc dev 2 0"), ANSWER("mmc2(part 0) is current device\nmmc2 blocks: 16384 x 512\n")},
    {CONSOLE("mmc dev 2 0 && mmc info"), ANSWER("mmc2(part 0) is current device\nRd Block Len: 512\n"
                                               "MMC version 5.1\nCapacity: 8.0 MiB\nmmc2 blocks: 16384 x 512\n")},
    {CONSOLE("nvme info"), ANSWER("")}, {CONSOLE("usb storage"), ANSWER("")},
    {CONSOLE("part list mmc 2"), ANSWER("Partition Map for MMC device 2  --   Partition Type: EFI\n"
                                        "Part\tStart LBA\tEnd LBA\t\tName\n 1\t0x800\t0x1fff\t\"rootfs\"\n")},
};

#include "nor.h"
#ifdef __APPLE__
#include "card.h"
#endif

// The RAM fixture acknowledges only the handoff vocabulary. Python checks
// the exact commands, payloads, addresses and CRCs against the input files.
static int ram_command(const char *cmd) {
    if (!strcmp(cmd, CONSOLE("bdinfo"))) {
        console=use_k1 ? ANSWER("model: spacemit k1-x MUSE-Pi-Pro board\ncompatible: spacemit,k1x\n"
                                "DRAM bank = 0x0\n-> start = 0x00000000\n-> size = 0x80000000\n"
                                "DRAM bank = 0x1\n-> start = 0x100000000\n-> size = 0x380000000\nrelocaddr = 0x7fe00000\n")
                       : ANSWER("DRAM bank = 0x0\n-> start = 0x100000000\n-> size = 0x200000000\nrelocaddr = 0x2fe000000\n");
    } else if (!strncmp(cmd, "UCmd:itest.l ", 13)) {
        if (mode("ram-crc")) { strcpy(reply, "FAILmismatch"); return 1; }
    } else if (!strcmp(cmd, "ACmd:run ramboot_cmd")) {
        if (mode("ram-noack")) { strcpy(reply, "FAILnot acknowledged"); return 1; }
    } else if (strncmp(cmd, "UCmd:cp.b ", 10) && strncmp(cmd, "UCmd:crc32 ", 11) &&
               strncmp(cmd, "UCmd:env import ", 16)) return 0;
    strcpy(reply, "OKAY");
    return 1;
}

static int loader_command(const char *cmd) {
    if (ram_loader && ram_command(cmd)) return 1;
    if (with_nor && nor_command(cmd)) return 1;
    if (!strcmp(cmd, "oem speed:super-speed")) {
        strcpy(reply, mode("speed-reject") ? "FAILunsupported" : "OKAY");
        return 1;
    }
    if (!strncmp(cmd, "UCmd:", 5)) {
        strcpy(reply, "OKAY");
#ifdef __APPLE__
        if (card_command(cmd)) return 1;
#endif
        // Both loaders can return the physical EEPROM via the I2C console.
        if (!strcmp(cmd, CONSOLE("i2c dev 1 && i2c md 50 0.1 100"))) {
            static char dump[1024];
            load_fixture(mode("other-eeprom") ? "other.tlv" : "board.tlv", 256);
            int n=snprintf(dump, sizeof(dump), "SERIALD_BEGIN\n");
            for (unsigned i=0; i<256; i+=16) {
                n+=snprintf(dump+n, sizeof(dump)-n, "%04x:", i);
                for (unsigned j=0; j<16; j++)
                    n+=snprintf(dump+n, sizeof(dump)-n, " %02x", upload_data[i+j]);
                dump[n++]='\n';
            }
            assert(n+sizeof("SERIALD_END\n")<=sizeof(dump));
            strcpy(dump+n, "SERIALD_END\n");
            console=dump;
            upload_size=0;
            return 1;
        }
        const struct response *responses=use_k1 ? k1_responses : k3_responses;
        size_t bytes=use_k1 ? sizeof(k1_responses) : sizeof(k3_responses);
        for (size_t i=0; i<bytes/sizeof(*responses); i++) {
            if (!strcmp(cmd, responses[i].command)) {
                console=responses[i].text;
                return 1;
            }
        }
        if (!strcmp(cmd, use_k1 ? "UCmd:gpt write mmc 2 'name=rootfs,start=1048576,size=7323136;'"
                                : "UCmd:gpt write scsi 0 'name=rootfs,start=1048576,size=7323136;'")) {
            assert(!new_layout);
            new_layout=1;
        } else if (!strcmp(cmd, use_k1 ? "UCmd:gpt verify mmc 2" : "UCmd:gpt verify scsi 0")) {
            assert(new_layout);
        } else if (!strcmp(cmd, use_k1 ? "UCmd:mmc dev 2 0" : "UCmd:scsi device 0") ||
                   (use_k1 && !strcmp(cmd, "UCmd:mmc read 8000000 0 800"))) {
            return 1;
        } else if (!strcmp(cmd, use_k1 ? "UCmd:mmc write 8000000 800 aa0" : "UCmd:scsi write 140000000 800 aa0")) {
            assert(new_layout && staged==sizeof(rootfs) && !remaining && !written);
            written=1;
        } else if (written && !strcmp(cmd, use_k1 ? "UCmd:mmc read 8000000 800 800"
                                                 : CONSOLE("scsi read 140100000 800 800"))) {
            read_begin=0;
            read_size=1 << 20;
            if (!use_k1) console=ANSWER("");
        } else if (written && !strcmp(cmd, use_k1 ? "UCmd:mmc read 8000000 1000 2a0"
                                                 : CONSOLE("scsi read 140100000 1000 2a0"))) {
            read_begin=1 << 20;
            read_size=sizeof(rootfs)-read_begin;
            if (!use_k1) console=ANSWER("");
        } else {
            console="SERIALD_BEGIN\nunknown device\n";
            strcpy(reply, "FAILunknown device");
        }
        return 1;
    }

    const char *memory=use_k1 ? "oem read:mem 0x8000000 0x" : "oem read:mem 0x140100000 0x";
    if (use_k1 && !strcmp(cmd, "oem read:mem 0x8000000 0x20")) {
        memcpy(upload_data, nonce, sizeof(nonce));
        upload_size=sizeof(nonce);
    } else if (read_size && !strncmp(cmd, memory, strlen(memory))) {
        assert(read_size == strtoul(strrchr(cmd, ' ')+1, NULL, 16));
        memcpy(upload_data, rootfs + read_begin, read_size);
        if (corrupt && read_begin) upload_data[read_size-1]^=1;
        upload_size=read_size;
        read_size=0;
    } else if (!strcmp(cmd, "oem read:__decklab_raw_disk_partition_table_probe__ 0x00000000") ||
               !strcmp(cmd, use_k1 ? "oem read:mem 0x8000000 0x100000" : "oem read:mem 0x140100000 0x100000")) {
        load_fixture(new_layout ? "fresh.raw" : "table.raw", 1 << 20);
    } else if (!strcmp(cmd, "oem read:console")) {
        upload_size=console ? (unsigned)strlen(console) : 0;
        if (console) memcpy(upload_data, console, upload_size);
        console=NULL;
    } else if (!strcmp(cmd, "oem read:mem 0x140100000 0x100")) {
        load_fixture(mode("other-eeprom") ? "other.tlv" : "board.tlv", 256);
    } else if (!strncmp(cmd, "oem read:mem 0x180000000 0x", strlen("oem read:mem 0x180000000 0x"))) {
        load_fixture("board.dtb", (unsigned)strtoul(strrchr(cmd, ' ')+1, NULL, 16));
    } else if (!strcmp(cmd, "upload") && upload_size) {
        snprintf(reply, sizeof(reply), "DATA%08x", upload_size);
        upload_ready=1;
        return 1;
    } else return 0;
    snprintf(reply, sizeof(reply), "OKAY%08x", upload_size);
    return 1;
}

static void command(struct device *dev, const char *cmd) {
    if (stage_for(dev)==2 && k1_flash_eeprom) {
        if (!strcmp(cmd, "getvar:version-bootloader")) {
            strcpy(reply, "OKAYU-Boot 2022.10spacemit-g4a312b0027-decklab-k1-flash");
            return;
        }
        if (!strcmp(cmd, "getvar:decklab-eeprom-serial")) {
            k1_board_serial();
            return;
        }
    }
    if (stage_for(dev) && loader_command(cmd)) return;
    const char *answer="FAILunsupported";
    if (!strcmp(cmd, "getvar:version-IC")) answer= dev==&k1 ? "OKAYSPA3607" : "OKAYSPA3609";
    if (!stage_for(dev) && !strcmp(cmd, "getvar:version-brom")) answer="OKAY1.0";
    if (!strcmp(cmd, "getvar:version-bootloader")) {
        answer=stage_for(dev)!=2 ? "OKAYfixture" : dev==&k1 && !ram_loader ?
            "OKAYU-Boot 2022.10-disk-decklab-k1-nor" : "OKAYU-Boot 2022.10-seriald-ram";
    }
    if (!strcmp(cmd, "getvar:serialno"))
        answer=dev==&k1 ? "OKAYtest-k1-001" : uppercase_k3 ? "OKAYTEST-K3-001" : "OKAYtest-k3-001";
    if (dev==&k3 && stage_for(dev)==2 && !strcmp(cmd, "getvar:mtd-size")) answer="OKAYNULL";
    // The K1 firmware-only fixture has no system disk. Do not advertise a
    // known partition namespace and then attempt to read an absent GPT.
    if (!strcmp(cmd, "getvar:partition-size:__decklab_raw_disk_partition_table_probe__"))
        answer=k1_flash_eeprom ? "FAILunsupported" : "FAILno such partition";
    if (!strcmp(cmd, "getvar:product")) answer="OKAYfixture";
    if (!strcmp(cmd, "getvar:platform")) answer="OKAYspacemit";
    if (!strcmp(cmd, "getvar:max-download-size")) answer=ram_loader ? "OKAY0x10000000" : "OKAY0x1000000";
    if (!strcmp(cmd, "getvar:blk-size")) answer=mode("resize") ? "OKAY8M" : "OKAY4M";
    if (!strcmp(cmd, "getvar:partition-size:rootfs")) answer="OKAY3M";
    if (!strcmp(cmd, "flash:gpt") || !strcmp(cmd, "flash:rootfs")) answer="OKAY";
    if (!strcmp(cmd, "continue")) {
        if (++next_stage == 2) fixture_stage(1);
        answer="OKAY";
    }
    if (acknowledge_reboot && stage_for(dev)==2 && !strcmp(cmd, "reboot")) answer="OKAY";
    if (!strcmp(cmd, "flash:fixture")) answer="OKAY";
    if (!strncmp(cmd, "download:", 9)) {
        remaining=(unsigned)strtoul(cmd+9, NULL, 16);
        nor_size=with_nor && remaining<=sizeof(nor_payload) ? remaining : 0;
        snprintf(reply, sizeof(reply), "DATA%08x", remaining);
        return;
    }
    snprintf(reply, sizeof(reply), "%s", answer);
}
int libusb_bulk_transfer(struct device *handle, uint8_t endpoint, void *data, int length,
                         int *done, unsigned timeout) {
    assert(handle && handle == claimed && timeout && length>0);
    *done=0;
    if (endpoint==(rom(handle) ? 0x81 : 0x84)) {
        if (mode("drain-error")) return -4;
        if (mode("busy-drain")) return 0;
        if (!reply[0] && upload_ready) {
            assert(length <= (int)(upload_size - upload_offset));
            memcpy(data, upload_data + upload_offset, length);
            *done=length;
            upload_offset += length;
            if (upload_offset == upload_size) {
                upload_offset=upload_size=upload_ready=0;
                strcpy(reply, "OKAY");
            }
            return 0;
        }
        if (!reply[0]) return -7;
        assert(length>=65);
        memset(data,0,65);
        memcpy(data,reply,strlen(reply));
        reply[0]=0;
        *done=mode("oversize") ? length+1 : 65;
        return 0;
    }
    assert(endpoint==(rom(handle) ? 2 : 3));
    *done=length;
    if (remaining) {
        assert(remaining>=(unsigned)length);
        if (ram_loader) {
            char line[8+2*1024+1]="payload:";
            assert(length<=1024);
            for (int i=0; i<length; i++)
                snprintf(line+8+2*i, 3, "%02x", ((const unsigned char *)data)[i]);
            trace(line);
        } else trace("payload");
        if (nor_size) memcpy(nor_payload + nor_size - remaining, data, length);
        if (use_k1 && remaining==sizeof(nonce) && length==(int)sizeof(nonce)) {
            // The K1 executor verifies its RAM download buffer before selecting a disk.
            memcpy(nonce, data, sizeof(nonce));
#ifdef __APPLE__
        } else if (card_active) {
            assert(!new_layout && card_used+remaining<=sizeof(card_data));
            memcpy(card_data+card_used,data,length);
            card_used+=length;
#endif
        } else if (new_layout) {
            assert(!written && staged+remaining==sizeof(rootfs));
            memcpy(rootfs+staged, data, length);
            staged+=length;
        }
        if (mode("normal")) {
            unsigned char expected = remaining == 257 ? 0x5a : 0xa5;
            for (int i = 0; i < length; i++) assert(((unsigned char *)data)[i] == expected);
        }
        if (mode("short-data")) { --*done; return 0; }
        remaining-=(unsigned)length;
        if (!remaining) strcpy(reply,"OKAY");
    } else {
        char cmd[257];
        assert(length<257);
        memcpy(cmd,data,length);
        cmd[length]=0;
        trace(cmd);
        if (mode("short-write")) { --*done; return 0; }
        if (mode("unplug") || (mode("speed-lost") && !strcmp(cmd, "oem speed:super-speed"))) return -4;
        command(handle,cmd);
    }
    return 0;
}
