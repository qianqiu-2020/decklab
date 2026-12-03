#define WIN32_LEAN_AND_MEAN
#include "restricted_station.h"

#include <sddl.h>
#include <shlobj.h>
#include <stdio.h>
#include <stdlib.h>
#include <wchar.h>

static BOOL valid_pipe(void)
{
    HANDLE reader, writer;
    if (!CreatePipe(&reader, &writer, NULL, 0))
        return FALSE;
    CloseHandle(reader);
    CloseHandle(writer);
    return TRUE;
}

static BOOL private_desktop(void)
{
    DWORD bytes;
    USEROBJECTFLAGS flags;
    wchar_t name[64];
    return GetUserObjectInformationW(GetProcessWindowStation(), UOI_FLAGS, &flags, sizeof(flags), &bytes) &&
        !(flags.dwFlags & WSF_VISIBLE) &&
        GetUserObjectInformationW(GetThreadDesktop(GetCurrentThreadId()), UOI_NAME, name, sizeof(name), &bytes) &&
        wcscmp(name, L"DeckLab") == 0;
}

static BOOL denied_elevated_write(DWORD parent)
{
    HANDLE process = OpenProcess(PROCESS_VM_WRITE, FALSE, parent);
    if (!process)
        return GetLastError() == ERROR_ACCESS_DENIED;
    CloseHandle(process);
    return FALSE;
}

static BOOL denied_high_file(void)
{
    HANDLE file = CreateFileW(L"high-integrity.data", GENERIC_WRITE, FILE_SHARE_READ, NULL,
                             OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, NULL);
    if (file == INVALID_HANDLE_VALUE)
        return GetLastError() == ERROR_ACCESS_DENIED;
    CloseHandle(file);
    return FALSE;
}

static int run_child(DWORD parent_pid)
{
    BOOL eligible = TRUE;
    DWORD error = DeckLabNeedsRestrictedStation(&eligible);
    BOOL admin = IsUserAnAdmin();
    BOOL desktop = private_desktop();
    BOOL pipe = valid_pipe();
    BOOL file_denied = denied_high_file();
    BOOL parent_denied = denied_elevated_write(parent_pid);
    FILE *result = _wfopen(L"child.txt", L"w");
    if (!result)
        return 1;
    fprintf(result, "policy_error=%lu eligible=%d admin=%d private_desktop=%d pipe=%d "
                    "high_file_denied=%d high_process_denied=%d\n",
            error, eligible, admin, desktop, pipe, file_denied, parent_denied);
    fclose(result);
    return (error == ERROR_SUCCESS && !eligible && !admin && desktop && pipe && file_denied && parent_denied) ? 0 : 1;
}

static BOOL high_integrity_fixture(void)
{
    PSECURITY_DESCRIPTOR descriptor;
    if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(L"S:(ML;;NW;;;HI)",
            SDDL_REVISION_1, &descriptor, NULL))
        return FALSE;
    SECURITY_ATTRIBUTES security = {sizeof(security), descriptor, FALSE};
    HANDLE file = CreateFileW(L"high-integrity.data", GENERIC_WRITE, 0, &security,
                             CREATE_NEW, FILE_ATTRIBUTE_NORMAL, NULL);
    LocalFree(descriptor);
    if (file == INVALID_HANDLE_VALUE)
        return FALSE;
    return CloseHandle(file);
}

static DWORD launch_self(void)
{
    wchar_t image[512], directory[512], command_line[580];
    DWORD image_length = GetModuleFileNameW(NULL, image, ARRAYSIZE(image));
    DWORD directory_length = GetCurrentDirectoryW(ARRAYSIZE(directory), directory);
    if (!image_length || image_length >= ARRAYSIZE(image) ||
            !directory_length || directory_length >= ARRAYSIZE(directory))
        return ERROR_BUFFER_OVERFLOW;

    swprintf(command_line, ARRAYSIZE(command_line), L"\"%ls\" --child %lu", image, GetCurrentProcessId());
    DeckLabRestrictedStation child;
    HWINSTA original_station = GetProcessWindowStation();
    DWORD error = DeckLabStartRestrictedStation(image, command_line, directory, NULL, &child);
    if (error)
        return error;

    DWORD state = WaitForSingleObject(child.process, 10000);
    DWORD code = ERROR_GEN_FAILURE;
    if (state == WAIT_OBJECT_0) {
        if (!GetExitCodeProcess(child.process, &code))
            code = GetLastError();
    } else if (state == WAIT_TIMEOUT) {
        TerminateProcess(child.process, WAIT_TIMEOUT);
        code = WAIT_TIMEOUT;
    }
    DeckLabCloseRestrictedStation(&child);
    if (GetProcessWindowStation() != original_station)
        return ERROR_INVALID_HANDLE;
    return code;
}

int wmain(int argc, wchar_t **argv)
{
    if (argc == 3 && wcscmp(argv[1], L"--child") == 0)
        return run_child(wcstoul(argv[2], NULL, 10));

    BOOL eligible = FALSE;
    DWORD error = DeckLabNeedsRestrictedStation(&eligible);
    DeckLabRestrictedStation unused;
    wchar_t invalid[] = L"unused.exe";
    DWORD parameter_check = DeckLabStartRestrictedStation(L"unused.exe", invalid, L"C:\\", NULL, &unused);
    const BOOL standard = (argc == 2 || argc == 3) && wcscmp(argv[1], L"--ordinary") == 0;
    if (error == ERROR_SUCCESS && (eligible == standard || parameter_check != ERROR_INVALID_PARAMETER))
        error = ERROR_ACCESS_DENIED;
    if (error == ERROR_SUCCESS) {
        if (standard) {
            if (IsUserAnAdmin() || launch_self() != ERROR_NOT_SUPPORTED)
                error = ERROR_ACCESS_DENIED;
        } else if (!high_integrity_fixture()) {
            error = ERROR_GEN_FAILURE;
        } else {
            error = launch_self();
        }
    }

    FILE *result = _wfopen(standard && argc == 3 ? argv[2] : L"parent.txt", L"w");
    if (!result)
        return 1;
    fprintf(result, "ordinary=%d eligible=%d status=%lu invalid_path=%lu\n", standard, eligible, error, parameter_check);
    fclose(result);
    return error == ERROR_SUCCESS ? 0 : 1;
}
