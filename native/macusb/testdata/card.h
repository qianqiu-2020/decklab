// A small, in-memory removable disk in the simulated loader. Used only by
// the USB test runner. Accept only the advertised media.
#include <CommonCrypto/CommonDigest.h>

#define SD_ID "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
#define USB_ID "bcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890a"
#define CARD_SECTORS 262144U
static unsigned char card_data[8 << 20];
static unsigned card_used;
static int card_active;
static unsigned char *medium;
static const char *selected;

static int card_command(const char *cmd) {
    static char result[240];
    if (!strcmp(cmd, CONSOLE("deckmedia scan"))) {
        assert(!card_used);
        card_active=1;
        console=use_k1 ? ANSWER("DL_MEDIA sd 262144 " SD_ID "\nDL_END 1 1\n") :
            ANSWER("DL_MEDIA sd 262144 " SD_ID "\nDL_MEDIA usb2 262144 " USB_ID " 1209:7abc\nDL_END 1 2\n");
        return 1;
    }
    if (!card_active) return 0;
    const char *hash="UCmd:echo SERIALD_BEGIN && deckmedia hash ";
    const char *write="UCmd:deckmedia write ";
    const int reading=!strncmp(cmd,hash,strlen(hash));
    if (!reading && strncmp(cmd,write,strlen(write))) return 0;
    char key[8], id[65];
    unsigned begin=0, count=0;
    int consumed=0;
    const char *args=cmd+strlen(reading ? hash : write);
    assert(sscanf(args,"%7s %64s %x %x%n",key,id,&begin,&count,&consumed)==4);
    assert(!strcmp(args+consumed,reading ? " && echo SERIALD_END" : ""));
    assert((!strcmp(key,"sd") && !strcmp(id,SD_ID)) ||
           (!use_k1 && !strcmp(key,"usb2") && !strcmp(id,USB_ID)));
    assert(count && count<=sizeof(card_data)/512 && begin<=CARD_SECTORS-count);
    if (!medium) {
        assert(!reading);
        medium=calloc(CARD_SECTORS,512);
        assert(medium);
        selected=!strcmp(key,"sd") ? SD_ID : USB_ID;
    }
    assert(!strcmp(selected,id));
    unsigned char *p=medium+begin*512;
    if (!reading) {
        assert(card_used==count*512);
        memcpy(p,card_data,card_used);
        card_used=0;
        return 1;
    }
    assert(!card_used);
    unsigned char sum[CC_SHA256_DIGEST_LENGTH];
    assert(CC_SHA256(p,count*512,sum));
    if (corrupt) sum[0]^=1;
    int n=snprintf(result,sizeof(result),"SERIALD_BEGIN\nDL_HASH %x %x ",begin,count);
    for (size_t i=0; i<sizeof(sum); ++i)
        n+=snprintf(result+n,sizeof(result)-n,"%02x",sum[i]);
    assert(n+sizeof("\nSERIALD_END\n")<=sizeof(result));
    strcpy(result+n,"\nSERIALD_END\n");
    console=result;
    return 1;
}
