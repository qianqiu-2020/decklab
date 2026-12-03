#ifndef DECKLAB_RESTRICTED_STATION_H
#define DECKLAB_RESTRICTED_STATION_H

#include <windows.h>

typedef struct {
    HANDLE process;
    HWINSTA window_station;
    HDESK desktop;
} DeckLabRestrictedStation;

/* Returns a Win32 error. Eligible means a full administrator on a visible, interactive
 * Windows session with Admin Approval Mode disabled. An ordinary token returns FALSE. */
DWORD DeckLabNeedsRestrictedStation(BOOL *eligible);

/* Call from a single-threaded, protected launcher before reading application configuration.
 * The caller owns the provenance of image, arguments, working directory and environment.
 * image and directory are absolute local paths, command_line is writable, and environment
 * is a Unicode environment block (NULL inherits the caller's environment). Keep the result
 * alive until the child attaches to its private desktop. The caller must not retry as admin. */
DWORD DeckLabStartRestrictedStation(
    PCWSTR image, PWSTR command_line, PCWSTR directory, LPVOID environment,
    DeckLabRestrictedStation *station);

/* Close the launcher's handles without stopping the station. */
void DeckLabCloseRestrictedStation(DeckLabRestrictedStation *station);

#endif
