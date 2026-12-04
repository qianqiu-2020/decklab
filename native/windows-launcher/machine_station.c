#define WIN32_LEAN_AND_MEAN
#include "restricted_station.h"

#include <dpapi.h>
#include <shlobj.h>
#include <string.h>
#include <wchar.h>

enum { PATH_CAPACITY = 1024, DPAPI_FILE_LIMIT = 8192, LAN_TOKEN_LIMIT = 1024 };

static BOOL ordinary_token(void)
{
    HANDLE token;
    if (!OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &token))
        return FALSE;
    TOKEN_ELEVATION elevation;
    DWORD size;
    BOOL ordinary = GetTokenInformation(token, TokenElevation, &elevation, sizeof(elevation), &size) &&
                    !elevation.TokenIsElevated && !IsUserAnAdmin();
    CloseHandle(token);
    return ordinary;
}

static BOOL local_data_path(PWSTR directory)
{
    DWORD length = GetEnvironmentVariableW(L"DECKLAB_BASE", directory, PATH_CAPACITY);
    if (length < 3 || length >= PATH_CAPACITY ||
            !(((directory[0] >= L'A' && directory[0] <= L'Z') ||
               (directory[0] >= L'a' && directory[0] <= L'z')) &&
              directory[1] == L':' && directory[2] == L'\\'))
        return FALSE;
    DWORD attributes = GetFileAttributesW(directory);
    return attributes != INVALID_FILE_ATTRIBUTES && (attributes & FILE_ATTRIBUTE_DIRECTORY);
}

static int hex_digit(BYTE value)
{
    if (value >= '0' && value <= '9')
        return value - '0';
    if (value >= 'a' && value <= 'f')
        return value - 'a' + 10;
    if (value >= 'A' && value <= 'F')
        return value - 'A' + 10;
    return -1;
}

static BOOL token_space(BYTE value)
{
    return value == ' ' || value == '\t' || value == '\r' || value == '\n';
}

static DWORD load_saved_lan_token(PCWSTR directory)
{
    SetLastError(ERROR_SUCCESS);
    if (GetEnvironmentVariableW(L"DECKLAB_AUTH_TOKEN", NULL, 0))
        return ERROR_SUCCESS;
    DWORD error = GetLastError();
    if (error != ERROR_SUCCESS && error != ERROR_ENVVAR_NOT_FOUND)
        return error;

    wchar_t path[PATH_CAPACITY];
    if (swprintf(path, ARRAYSIZE(path), L"%ls\\lan-token.dpapi", directory) < 0)
        return ERROR_BUFFER_OVERFLOW;
    HANDLE file = CreateFileW(path, GENERIC_READ, FILE_SHARE_READ, NULL, OPEN_EXISTING,
                              FILE_FLAG_OPEN_REPARSE_POINT, NULL);
    if (file == INVALID_HANDLE_VALUE) {
        error = GetLastError();
        return error == ERROR_FILE_NOT_FOUND ? ERROR_SUCCESS : error;
    }
    BY_HANDLE_FILE_INFORMATION info;
    BYTE encoded[DPAPI_FILE_LIMIT];
    DWORD length;
    error = ERROR_INVALID_DATA;
    if (!GetFileInformationByHandle(file, &info))
        error = GetLastError();
    else if (!(info.dwFileAttributes & (FILE_ATTRIBUTE_DIRECTORY | FILE_ATTRIBUTE_REPARSE_POINT)) &&
             !info.nFileSizeHigh && info.nFileSizeLow && info.nFileSizeLow <= sizeof(encoded)) {
        if (!ReadFile(file, encoded, info.nFileSizeLow, &length, NULL))
            error = GetLastError();
        else if (length == info.nFileSizeLow)
            error = ERROR_SUCCESS;
    }
    CloseHandle(file);
    if (error)
        return error;

    DWORD start = 0;
    while (start < length && token_space(encoded[start]))
        start++;
    while (length > start && token_space(encoded[length - 1]))
        length--;
    if (length == start || (length - start) % 2)
        return ERROR_INVALID_DATA;
    DWORD size = 0;
    for (DWORD position = start; position < length; position += 2) {
        int high = hex_digit(encoded[position]), low = hex_digit(encoded[position + 1]);
        if (high < 0 || low < 0)
            return ERROR_INVALID_DATA;
        encoded[size++] = (BYTE)((high << 4) | low);
    }

    DATA_BLOB encrypted = { size, encoded }, plaintext = {0};
    if (!CryptUnprotectData(&encrypted, NULL, NULL, NULL, NULL, CRYPTPROTECT_UI_FORBIDDEN, &plaintext))
        return GetLastError();
    error = ERROR_INVALID_DATA;
    wchar_t token[LAN_TOKEN_LIMIT + 1];
    size_t count = plaintext.cbData / sizeof(wchar_t);
    if (count && count <= LAN_TOKEN_LIMIT && plaintext.cbData % sizeof(wchar_t) == 0) {
        memcpy(token, plaintext.pbData, plaintext.cbData);
        size_t pos = 0;
        while (pos < count && token[pos] >= L'!' && token[pos] <= L'~')
            pos++;
        if (pos == count) {
            token[count] = L'\0';
            error = SetEnvironmentVariableW(L"DECKLAB_AUTH_TOKEN", token) ? ERROR_SUCCESS : GetLastError();
        }
    }
    SecureZeroMemory(token, sizeof(token));
    SecureZeroMemory(plaintext.pbData, plaintext.cbData);
    LocalFree(plaintext.pbData);
    return error;
}

static DWORD launch_station(PCWSTR parent, BOOL stop)
{
    if (!ordinary_token())
        return ERROR_ACCESS_DENIED;
    wchar_t data[PATH_CAPACITY], application[PATH_CAPACITY], image[PATH_CAPACITY], log[PATH_CAPACITY];
    wchar_t command[PATH_CAPACITY + 32];
    if (!local_data_path(data))
        return ERROR_PATH_NOT_FOUND;
    if (swprintf(application, ARRAYSIZE(application), L"%ls\\app", parent) < 0 ||
            swprintf(image, ARRAYSIZE(image), L"%ls\\decklab.exe", application) < 0 ||
            swprintf(log, ARRAYSIZE(log), L"%ls\\station-bootstrap.log", data) < 0 ||
            swprintf(command, ARRAYSIZE(command), L"\"%ls\" %ls", image,
                     stop ? L"station-stop" : L"station --no-browser") < 0)
        return ERROR_BUFFER_OVERFLOW;

    // Only the low-privilege stage uses the existing per-user LAN credential.
    DWORD error = stop ? ERROR_SUCCESS : load_saved_lan_token(data);
    if (error)
        return error;
    SECURITY_ATTRIBUTES inherit = {sizeof(inherit), NULL, TRUE};
    HANDLE input = CreateFileW(L"NUL", GENERIC_READ, FILE_SHARE_READ | FILE_SHARE_WRITE,
                               &inherit, OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, NULL);
    if (input == INVALID_HANDLE_VALUE)
        return GetLastError();
    HANDLE output = CreateFileW(log, FILE_APPEND_DATA, FILE_SHARE_READ | FILE_SHARE_WRITE,
                                &inherit, OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL, NULL);
    if (output == INVALID_HANDLE_VALUE) {
        error = GetLastError();
        CloseHandle(input);
        return error;
    }

    SIZE_T bytes = 0;
    InitializeProcThreadAttributeList(NULL, 1, 0, &bytes);
    LPPROC_THREAD_ATTRIBUTE_LIST attributes = LocalAlloc(LMEM_FIXED, bytes);
    if (!attributes) {
        error = ERROR_NOT_ENOUGH_MEMORY;
        goto close_streams;
    }
    if (!InitializeProcThreadAttributeList(attributes, 1, 0, &bytes)) {
        error = GetLastError();
        LocalFree(attributes);
        goto close_streams;
    }
    HANDLE streams[] = {input, output};
    PROCESS_INFORMATION process = {0};
    STARTUPINFOEXW startup = {0};
    startup.StartupInfo.cb = sizeof(startup);
    startup.StartupInfo.dwFlags = STARTF_USESTDHANDLES;
    startup.StartupInfo.hStdInput = input;
    startup.StartupInfo.hStdOutput = output;
    startup.StartupInfo.hStdError = output;
    startup.lpAttributeList = attributes;
    if (!UpdateProcThreadAttribute(attributes, 0, PROC_THREAD_ATTRIBUTE_HANDLE_LIST, streams,
                                    sizeof(streams), NULL, NULL) ||
            !CreateProcessW(image, command, NULL, NULL, TRUE,
                            DETACHED_PROCESS | EXTENDED_STARTUPINFO_PRESENT, NULL,
                            application, &startup.StartupInfo, &process)) {
        error = GetLastError();
    } else {
        CloseHandle(process.hThread);
        DWORD wait = WaitForSingleObject(process.hProcess, stop ? 42000 : 7000);
        if (wait == WAIT_OBJECT_0) {
            if (!GetExitCodeProcess(process.hProcess, &error))
                error = GetLastError();
            else if (!error && !stop)
                error = ERROR_PROCESS_ABORTED;
        } else if (wait == WAIT_TIMEOUT) {
            error = stop ? ERROR_TIMEOUT : ERROR_SUCCESS;
        } else {
            error = GetLastError();
        }
        CloseHandle(process.hProcess);
    }
    DeleteProcThreadAttributeList(attributes);
    LocalFree(attributes);
close_streams:
    CloseHandle(input);
    CloseHandle(output);
    return error;
}

int wmain(int argc, wchar_t **argv)
{
    if (!SetDefaultDllDirectories(LOAD_LIBRARY_SEARCH_SYSTEM32))
        return (int)GetLastError();
    wchar_t image[PATH_CAPACITY], parent[PATH_CAPACITY], command[PATH_CAPACITY + 32];
    DWORD length = GetModuleFileNameW(NULL, image, ARRAYSIZE(image));
    if (!length || length >= ARRAYSIZE(image))
        return ERROR_BUFFER_OVERFLOW;
    wcscpy(parent, image);
    wchar_t *name = wcsrchr(parent, L'\\');
    if (!name || _wcsicmp(name + 1, L"DeckLabMachineLauncher.exe") != 0)
        return ERROR_INVALID_NAME;
    *name = L'\0';

    if (argc == 2 && wcscmp(argv[1], L"--restricted-start") == 0)
        return (int)launch_station(parent, FALSE);
    if (argc == 2 && wcscmp(argv[1], L"--restricted-stop") == 0)
        return (int)launch_station(parent, TRUE);
    const BOOL stop = argc == 2 && wcscmp(argv[1], L"--stop") == 0;
    if (argc != 1 && !stop)
        return ERROR_INVALID_PARAMETER;

    BOOL eligible;
    DWORD error = DeckLabNeedsRestrictedStation(&eligible);
    if (error)
        return (int)error;
    if (!eligible)
        return (int)launch_station(parent, stop);
    if (swprintf(command, ARRAYSIZE(command), L"\"%ls\" --restricted-%ls",
                 image, stop ? L"stop" : L"start") < 0)
        return ERROR_BUFFER_OVERFLOW;

    DeckLabRestrictedStation child;
    error = DeckLabStartRestrictedStation(image, command, parent, NULL, &child);
    if (error)
        return (int)error;
    DWORD wait = WaitForSingleObject(child.process, stop ? 50000 : 25000);
    if (wait == WAIT_OBJECT_0) {
        if (!GetExitCodeProcess(child.process, &error))
            error = GetLastError();
    } else {
        error = wait == WAIT_TIMEOUT ? ERROR_TIMEOUT : GetLastError();
    }
    DeckLabCloseRestrictedStation(&child);
    return (int)error;
}
