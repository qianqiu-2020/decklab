// Local NOR fixture. K1 rewrites its layout by partition name. K3 uses
// an in-memory MTD map and can read the entire device back for comparison.
static unsigned char nor[8 << 20], nor_payload[1024];
static unsigned nor_size, nor_written;

static int nor_command(const char *cmd) {
    static const struct {
        const char *name, *k1_size, *k3_size;
        unsigned k3_offset;
    } parts[] = {
        {"bootinfo", "128K", "128K", 0}, {"fsbl", "256K", "512K", 128 << 10},
        {"env", "64K", "64K", 640 << 10}, {"esos", NULL, "1M", 704 << 10},
        {"opensbi", "192K", "384K", 1728 << 10}, {"uboot", "3456K", "4M", 2112 << 10},
    };
    strcpy(reply,"OKAY");
    if (!strcmp(cmd,"getvar:mtd-size")) {
        strcpy(reply,use_k1 ? "OKAY4M" : "OKAY8M");
    } else if (use_k1 && !strcmp(cmd,"flash:mtd")) {
        assert(nor_size && !remaining);
        nor_size=0;
    } else if (!use_k1 && !strcmp(cmd,CONSOLE("mtd list"))) {
        console=ANSWER("* test-nor\ntype: NOR flash\nblock size: 0x1000 bytes\n"
                       "- 0x0-0x800000 : \"test-nor\"\n"
                       "- 0x0-0x20000 : \"bootinfo\"\n- 0x20000-0xa0000 : \"fsbl\"\n"
                       "- 0xa0000-0xb0000 : \"env\"\n- 0xb0000-0x1b0000 : \"esos\"\n"
                       "- 0x1b0000-0x210000 : \"opensbi\"\n- 0x210000-0x610000 : \"uboot\"\n");
    } else if (!strcmp(cmd,CONSOLE("mtdparts")) ||
               !strncmp(cmd,"UCmd:echo SERIALD_BEGIN && env set mtd",strlen("UCmd:echo SERIALD_BEGIN && env set mtd"))) {
        console=ANSWER("");
    } else if (!use_k1 && !strcmp(cmd,"oem read:mtd 0x00000000")) {
        upload_size=sizeof(nor);
        memcpy(upload_data,nor,upload_size);
        if (corrupt && nor_written) upload_data[128 << 10]^=1;
        snprintf(reply,sizeof(reply),"OKAY%08x",upload_size);
    } else {
        for (size_t i=0; i<sizeof(parts)/sizeof(*parts); ++i) {
            const char *name=parts[i].name;
            const char *size=use_k1 ? parts[i].k1_size : parts[i].k3_size;
            if (!size) continue;
            char expected[128];
            snprintf(expected,sizeof(expected),"getvar:partition-size:%s",name);
            if (!strcmp(cmd,expected)) {
                snprintf(reply,sizeof(reply),"OKAY%s",size);
                return 1;
            }
            if (use_k1) {
                snprintf(expected,sizeof(expected),"flash:%s",name);
            } else {
                snprintf(expected,sizeof(expected),"UCmd:mtd erase %s 0 1000 && mtd write %s 140000000 0 %x",
                         name,name,nor_size);
            }
            if (strcmp(cmd,expected)) continue;
            assert(nor_size && !remaining);
            if (!use_k1) {
                assert(nor_size <= sizeof(nor_payload));
                assert(parts[i].k3_offset + nor_size <= sizeof(nor));
                memcpy(nor+parts[i].k3_offset,nor_payload,nor_size);
                nor_written=1;
            }
            nor_size=0;
            return 1;
        }
        return 0;
    }
    return 1;
}
