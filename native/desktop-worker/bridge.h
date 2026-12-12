#ifndef DESKTOP_BRIDGE_H
#define DESKTOP_BRIDGE_H

#include <stdlib.h>
#include "../freerdp/decklab_rdp.h"

/* Keep the installed library independent from the Go executable. Only
 * resolve the absolute path selected by the installation. */
typedef struct desktop_bridge desktop_bridge;
desktop_bridge* bridge_load(const char* path);
int bridge_init(desktop_bridge*, const dl_rdp_options*, uintptr_t);
int bridge_start(desktop_bridge*, uint32_t);
uint32_t bridge_error(desktop_bridge*, char*, uint32_t);
int bridge_pointer(desktop_bridge*, uint32_t, uint32_t, uint32_t, int32_t);
int bridge_key(desktop_bridge*, uint32_t, uint32_t, uint32_t);
uint32_t bridge_keycode(desktop_bridge*, const char*);
int bridge_text(desktop_bridge*, const uint16_t*, uint32_t, int);
int bridge_read(desktop_bridge*, uint16_t*, uint32_t*, uint32_t*);
int bridge_release(desktop_bridge*);
void bridge_free(desktop_bridge*);
#endif
