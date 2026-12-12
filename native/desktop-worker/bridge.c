//go:build cgo

#include "bridge.h"
#include "_cgo_export.h"

#ifdef _WIN32
#include <windows.h>
typedef HMODULE module;
#define LOOKUP GetProcAddress
#define UNLOAD FreeLibrary
static module load(const char* path) {
    int count = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, path, -1, NULL, 0);
    if (count <= 1) return NULL;
    wchar_t* wide = calloc(count, sizeof(wchar_t));
    if (!wide) return NULL;
    module dll = NULL;
    if (MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, path, -1, wide, count))
        dll = LoadLibraryExW(wide, NULL, LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32);
    free(wide);
    return dll;
}
#else
#include <dlfcn.h>
#define LOOKUP dlsym
#define UNLOAD dlclose
typedef void* module;
static module load(const char* path) { return dlopen(path, RTLD_NOW | RTLD_LOCAL); }
#endif

#define COMMAND_TIMEOUT 2500
#define ENTRY(member) __typeof__(&dl_rdp_##member) member
struct desktop_bridge {
    module dll;
    dl_rdp* handle;
    ENTRY(abi_version);
    ENTRY(new);
    ENTRY(start);
    ENTRY(error);
    ENTRY(pointer);
    ENTRY(key);
    ENTRY(keycode);
    ENTRY(text);
    ENTRY(clipboard_read);
    ENTRY(clipboard_write);
    ENTRY(release_all);
    ENTRY(free);
};

static void paint(void* user, const uint8_t* pixels, uint32_t width, uint32_t height,
                  uint32_t stride, uint32_t x, uint32_t y, uint32_t w, uint32_t h,
                  uint64_t generation) {
    desktopPaint((uintptr_t)user, (uint8_t*)pixels, width, height, stride, x, y, w, h, generation);
}

static void closed(void* user) { desktopClosed((uintptr_t)user); }

desktop_bridge* bridge_load(const char* path) {
    desktop_bridge* b = calloc(1, sizeof(*b));
    if (!b) return NULL;
    b->dll = load(path);
    if (!b->dll) goto failed;
#define REQUIRE(member) do { \
    b->member = (__typeof__(b->member))LOOKUP(b->dll, "dl_rdp_" #member); \
    if (!b->member) goto failed; \
} while(0)
    REQUIRE(abi_version);
    if (b->abi_version() != DL_RDP_ABI_VERSION) goto failed;
    REQUIRE(new);
    REQUIRE(start);
    REQUIRE(error);
    REQUIRE(pointer);
    REQUIRE(key);
    REQUIRE(keycode);
    REQUIRE(text);
    REQUIRE(clipboard_write);
    REQUIRE(clipboard_read);
    REQUIRE(release_all);
    REQUIRE(free);
    return b;
failed:
    if (b->dll) UNLOAD(b->dll);
    free(b);
    return NULL;
}

int bridge_init(desktop_bridge* b, const dl_rdp_options* options, uintptr_t user) {
    b->handle = b->new(options, paint, closed, (void*)user);
    return b->handle != NULL;
}
int bridge_start(desktop_bridge* b, uint32_t ms) { return b->start(b->handle, ms); }
uint32_t bridge_error(desktop_bridge* b, char* buffer, uint32_t size) {
    return b->error(b->handle, buffer, size);
}
int bridge_pointer(desktop_bridge* b, uint32_t x, uint32_t y, uint32_t buttons, int32_t steps) {
    return b->pointer(b->handle, x, y, buttons, steps, COMMAND_TIMEOUT);
}
int bridge_key(desktop_bridge* b, uint32_t key, uint32_t unicode_key, uint32_t down) {
    return b->key(b->handle, key, unicode_key, down, COMMAND_TIMEOUT);
}
uint32_t bridge_keycode(desktop_bridge* b, const char* name) { return b->keycode(name); }
int bridge_text(desktop_bridge* b, const uint16_t* text, uint32_t n, int clipboard) {
    return (clipboard ? b->clipboard_write : b->text)(b->handle, text, n, COMMAND_TIMEOUT);
}
int bridge_read(desktop_bridge* b, uint16_t* text, uint32_t* written, uint32_t* available) {
    return b->clipboard_read(b->handle, text, DL_RDP_MAX_CLIPBOARD_UNITS, written, available, COMMAND_TIMEOUT);
}
int bridge_release(desktop_bridge* b) { return b->release_all(b->handle, COMMAND_TIMEOUT); }
void bridge_free(desktop_bridge* b) {
    if (b->handle) b->free(b->handle);
    UNLOAD(b->dll);
    free(b);
}
