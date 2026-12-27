/* A local ABI fixture with no transport. Invalid input fails synchronously. */
#include "../../freerdp/decklab_rdp.h"
#include <stdlib.h>
#include <string.h>
#ifdef TRACE_LIVE
#include <stdio.h>
#define TRACE(text) fputs(text, stderr)
#else
#define TRACE(text) ((void)0)
#endif

struct dl_rdp {
    dl_rdp_frame_cb paint;
    dl_rdp_closed_cb closed;
    void* user;
    uint16_t data[128];
    uint32_t length;
    int timeout;
};

uint32_t dl_rdp_abi_version(void) { return DL_RDP_ABI_VERSION; }
dl_rdp* dl_rdp_new(const dl_rdp_options* o, dl_rdp_frame_cb paint, dl_rdp_closed_cb closed, void* user) {
    if (!o || o->size != sizeof(*o) || o->abi_version != DL_RDP_ABI_VERSION ||
        (strcmp(o->hostname, "example.test") && strcmp(o->hostname, "timeout.test")) || strcmp(o->domain, "LAB") ||
        strcmp(o->username, "operator") || strcmp(o->password, "demo") ||
        o->port != 3389 || o->width != 1280 || o->height != 800 ||
        strcmp(o->certificate_sha256, "")) return NULL;
    dl_rdp* s = calloc(1, sizeof(*s));
    s->timeout = !strcmp(o->hostname, "timeout.test");
    s->paint = paint; s->closed = closed; s->user = user;
    return s;
}
int dl_rdp_start(dl_rdp* s, uint32_t ms) {
    if (s->timeout) return 0;
    uint8_t pixels[24] = {0xe0,0x90,0x30,0, 1,2,3,0, 0,0,0,0, 4,5,6,0, 7,8,9,0, 0,0,0,0};
    s->paint(s->user,pixels,2,2,12,0,0,2,2,1);
    return ms == 20000;
}
uint32_t dl_rdp_error(dl_rdp* s,char* p,uint32_t n) {
    if (s->timeout && n >= sizeof("DECKLAB_RDP_START_TIMEOUT"))
        memcpy(p, "DECKLAB_RDP_START_TIMEOUT", sizeof("DECKLAB_RDP_START_TIMEOUT"));
    return 0;
}
int dl_rdp_pointer(dl_rdp* s,uint32_t x,uint32_t y,uint32_t b,int32_t steps,uint32_t ms) {
    if (b == 1) TRACE("left ");
    return x<2 && y<2 && b<=7 && steps>=-20 && steps<=20 && ms==2500;
}
int dl_rdp_key(dl_rdp* s,uint32_t v,uint32_t unicode,uint32_t down,uint32_t ms) {
    if (v == 0x2a && down) TRACE("shift ");
    return v>0 && unicode<=1 && down<=1 && ms==2500;
}
uint32_t dl_rdp_keycode(const char* name) {
    if (!strcmp(name,"VK_LSHIFT")) return 0x2a;
    if (!strcmp(name,"VK_RETURN")) return 0x1c;
    if (!strcmp(name,"VK_LCONTROL")) return 0x1d;
    if (!strcmp(name,"VK_V")) return 0x2f;
    return 0;
}
int dl_rdp_text(dl_rdp* s,const uint16_t* data,uint32_t n,uint32_t ms) {
    return n==2 && data[0]==0xd83d && data[1]==0xde00 && ms==2500;
}
int dl_rdp_clipboard_write(dl_rdp* s,const uint16_t* data,uint32_t n,uint32_t ms) {
    if (n>128 || ms!=2500) return 0;
    memcpy(s->data,data,n*2); s->length=n;
    return 1;
}
int dl_rdp_clipboard_read(dl_rdp* s,uint16_t* data,uint32_t n,uint32_t* written,uint32_t* avail,uint32_t ms) {
    if (s->length>n || ms!=2500) return 0;
    memcpy(data,s->data,s->length*2); *written=s->length; *avail=1;
    return 1;
}
int dl_rdp_release_all(dl_rdp* s,uint32_t ms) { TRACE("release "); return ms==2500; }
void dl_rdp_free(dl_rdp* s) { TRACE("close"); s->closed(s->user); free(s); }
