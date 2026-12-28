/*
 * Compile inside the pinned libusb source tree. Exercise the event channel
 * and a private CFRunLoop, never a real USB scan or a device claim.
 */
#include "os/darwin_usb.c"

static int blocked;

static void detach_during_stop(void *unused) {
    (void)unused;
    // Same lock order as darwin_devices_detached. A blocking second lock
    // would hang this test forever on the unmodified Darwin backend.
    usbi_mutex_lock(&active_contexts_lock);
    blocked = pthread_mutex_trylock(&darwin_cached_devices_mutex);
    if (blocked == 0)
        usbi_mutex_unlock(&darwin_cached_devices_mutex);
    usbi_mutex_unlock(&active_contexts_lock);
    CFRunLoopStop(CFRunLoopGetCurrent());
}

static void *events(void *unused) {
    (void)unused;
    CFRunLoopSourceContext ctx = {.perform = detach_during_stop};
    CFRunLoopSourceRef source = CFRunLoopSourceCreate(NULL, 0, &ctx);
    CFRunLoopRef loop = CFRunLoopGetCurrent();
    CFRunLoopAddSource(loop, source, kCFRunLoopDefaultMode);
    usbi_mutex_lock(&libusb_darwin_at_mutex);
    libusb_darwin_acfl = loop;
    libusb_darwin_acfls = source;
    usbi_cond_signal(&libusb_darwin_at_cond);
    usbi_mutex_unlock(&libusb_darwin_at_mutex);
    CFRunLoopRun();
    usbi_mutex_lock(&libusb_darwin_at_mutex);
    libusb_darwin_acfl = NULL;
    libusb_darwin_acfls = NULL;
    usbi_cond_signal(&libusb_darwin_at_cond);
    usbi_mutex_unlock(&libusb_darwin_at_mutex);
    CFRunLoopRemoveSource(loop, source, kCFRunLoopDefaultMode);
    CFRelease(source);
    return NULL;
}

int main(void) {
    alarm(15);
    // libusb_init creates this channel before any enumeration. The synthetic
    // shutdown loop below alone would not exercise the POSIX implementation.
    usbi_event_t event;
    if (usbi_create_event(&event) != 0)
        return 3;
    usbi_signal_event(&event);
    usbi_clear_event(&event);
    usbi_destroy_event(&event);
    puts("event channel created, signalled, cleared and closed");

    list_init(&darwin_cached_devices);
    for (int i = 0; i < 100; ++i) {
        init_count = 2;
        blocked = -1;
        usbi_mutex_lock(&libusb_darwin_at_mutex);
        if (pthread_create(&libusb_darwin_at, NULL, events, NULL) != 0)
            return 2;
        libusb_darwin_at_started = true;
        while (!libusb_darwin_acfl)
            usbi_cond_wait(&libusb_darwin_at_cond, &libusb_darwin_at_mutex);
        usbi_mutex_unlock(&libusb_darwin_at_mutex);
        darwin_exit(NULL);
        assert(init_count == 1 && libusb_darwin_at_started);
        darwin_exit(NULL);
        assert(init_count == 0 && !libusb_darwin_at_started);
        if (blocked != 0) {
            fprintf(stderr, "detach blocked by last libusb_exit (%d)\n", blocked);
            return 1;
        }
    }
    puts("100/100 detach callbacks completed during final shutdown");
    return 0;
}
