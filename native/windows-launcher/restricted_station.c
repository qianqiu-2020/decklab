#define WIN32_LEAN_AND_MEAN
#include "restricted_station.h"

#include <bcrypt.h>
#include <sddl.h>
#include <wchar.h>

static void *token_information(HANDLE token, TOKEN_INFORMATION_CLASS type)
{
    DWORD size = 0;
    if (GetTokenInformation(token, type, NULL, 0, &size) ||
            GetLastError() != ERROR_INSUFFICIENT_BUFFER)
        return NULL;
    void *information = LocalAlloc(LMEM_FIXED, size);
    if (!information)
        return NULL;
    if (GetTokenInformation(token, type, information, size, &size))
        return information;
    DWORD error = GetLastError();
    LocalFree(information);
    SetLastError(error);
    return NULL;
}

static DWORD token_integrity(HANDLE token, DWORD *level)
{
    TOKEN_MANDATORY_LABEL *label = token_information(token, TokenIntegrityLevel);
    if (!label)
        return GetLastError();
    *level = *GetSidSubAuthority(label->Label.Sid, *GetSidSubAuthorityCount(label->Label.Sid) - 1);
    LocalFree(label);
    return ERROR_SUCCESS;
}

static DWORD token_groups(HANDLE token, DWORD *admin, BOOL *interactive)
{
    TOKEN_GROUPS *groups = token_information(token, TokenGroups);
    if (!groups)
        return GetLastError();
    *admin = 0;
    *interactive = FALSE;
    for (DWORD i = 0; i < groups->GroupCount; i++) {
        SID_AND_ATTRIBUTES group = groups->Groups[i];
        if (IsWellKnownSid(group.Sid, WinBuiltinAdministratorsSid))
            *admin = group.Attributes;
        else if (IsWellKnownSid(group.Sid, WinInteractiveSid))
            *interactive = (group.Attributes & SE_GROUP_ENABLED) != 0;
    }
    LocalFree(groups);
    return ERROR_SUCCESS;
}

static DWORD current_policy(HANDLE token, BOOL *eligible)
{
    *eligible = FALSE;
    DWORD integrity, size;
    TOKEN_ELEVATION_TYPE kind;
    TOKEN_ELEVATION elevation;
    if (!GetTokenInformation(token, TokenElevationType, &kind, sizeof(kind), &size) ||
            !GetTokenInformation(token, TokenElevation, &elevation, sizeof(elevation), &size))
        return GetLastError();
    if (kind != TokenElevationTypeDefault || !elevation.TokenIsElevated)
        return ERROR_SUCCESS;

    DWORD admin;
    BOOL interactive;
    DWORD error = token_groups(token, &admin, &interactive);
    if (error || !interactive || !(admin & SE_GROUP_ENABLED))
        return error;
    error = token_integrity(token, &integrity);
    if (error || integrity != SECURITY_MANDATORY_HIGH_RID)
        return error;

    DWORD session;
    if (!GetTokenInformation(token, TokenSessionId, &session, sizeof(session), &size))
        return GetLastError();
    if (!session)
        return ERROR_SUCCESS;

    USEROBJECTFLAGS flags;
    if (!GetUserObjectInformationW(GetProcessWindowStation(), UOI_FLAGS, &flags, sizeof(flags), &size))
        return GetLastError();
    if (!(flags.dwFlags & WSF_VISIBLE))
        return ERROR_SUCCESS;

    DWORD uac;
    size = sizeof(uac);
    LSTATUS status = RegGetValueW(HKEY_LOCAL_MACHINE,
        L"SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Policies\\System",
        L"EnableLUA", RRF_RT_REG_DWORD | RRF_SUBKEY_WOW6464KEY, NULL, &uac, &size);
    if (status != ERROR_SUCCESS)
        return (DWORD)status;
    if (uac > 1)
        return ERROR_INVALID_DATA;
    *eligible = uac == 0;
    return ERROR_SUCCESS;
}

DWORD DeckLabNeedsRestrictedStation(BOOL *eligible)
{
    if (!eligible)
        return ERROR_INVALID_PARAMETER;
    *eligible = FALSE;
    HANDLE token;
    if (!OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &token))
        return GetLastError();
    DWORD error = current_policy(token, eligible);
    CloseHandle(token);
    return error;
}

static DWORD prepare_token(HANDLE original, PSID user, LPCWSTR user_text, HANDLE *restricted)
{
    BYTE admin[SECURITY_MAX_SID_SIZE], medium[SECURITY_MAX_SID_SIZE];
    DWORD admin_size = sizeof(admin), medium_size = sizeof(medium);
    if (!CreateWellKnownSid(WinBuiltinAdministratorsSid, NULL, admin, &admin_size) ||
            !CreateWellKnownSid(WinMediumLabelSid, NULL, medium, &medium_size))
        return GetLastError();
    SID_AND_ATTRIBUTES deny = {admin, 0};
    if (!CreateRestrictedToken(original, DISABLE_MAX_PRIVILEGE | LUA_TOKEN, 1, &deny, 0, NULL, 0, NULL, restricted))
        return GetLastError();

    TOKEN_MANDATORY_LABEL label = {{medium, SE_GROUP_INTEGRITY}};
    TOKEN_OWNER owner = {user};
    if (!SetTokenInformation(*restricted, TokenIntegrityLevel, &label, sizeof(label) + medium_size) ||
            !SetTokenInformation(*restricted, TokenOwner, &owner, sizeof(owner)))
        return GetLastError();

    wchar_t sddl[256];
    swprintf(sddl, ARRAYSIZE(sddl), L"D:P(A;;GA;;;SY)(A;;GA;;;%ls)", user_text);
    PSECURITY_DESCRIPTOR security;
    if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(sddl, SDDL_REVISION_1, &security, NULL))
        return GetLastError();

    // Windows uses the token's default DACL for anonymous child-process pipes.
    BOOL present, defaulted;
    TOKEN_DEFAULT_DACL acl = {0};
    DWORD error = ERROR_SUCCESS;
    if (!GetSecurityDescriptorDacl(security, &present, &acl.DefaultDacl, &defaulted))
        error = GetLastError();
    else if (!present || !acl.DefaultDacl)
        error = ERROR_INVALID_SECURITY_DESCR;
    else if (!SetTokenInformation(*restricted, TokenDefaultDacl, &acl, sizeof(acl)))
        error = GetLastError();
    LocalFree(security);
    return error;
}

static DWORD verify_token(HANDLE token, PSID expected_user, DWORD expected_session)
{
    TOKEN_USER *user = token_information(token, TokenUser);
    if (!user)
        return GetLastError();
    BOOL correct_user = EqualSid(user->User.Sid, expected_user);
    LocalFree(user);

    DWORD size, integrity, session, admin;
    BOOL interactive;
    TOKEN_ELEVATION elevation;
    TOKEN_MANDATORY_POLICY policy;
    DWORD ui_access;
    if (!GetTokenInformation(token, TokenElevation, &elevation, sizeof(elevation), &size) ||
            !GetTokenInformation(token, TokenSessionId, &session, sizeof(session), &size) ||
            !GetTokenInformation(token, TokenUIAccess, &ui_access, sizeof(ui_access), &size) ||
            !GetTokenInformation(token, TokenMandatoryPolicy, &policy, sizeof(policy), &size))
        return GetLastError();
    DWORD error = token_integrity(token, &integrity);
    if (error)
        return error;
    error = token_groups(token, &admin, &interactive);
    if (error)
        return error;
    if (!correct_user || !interactive || session != expected_session || elevation.TokenIsElevated ||
            (admin & SE_GROUP_ENABLED) || !(admin & SE_GROUP_USE_FOR_DENY_ONLY) ||
            integrity != SECURITY_MANDATORY_MEDIUM_RID || ui_access ||
            !(policy.Policy & TOKEN_MANDATORY_POLICY_NO_WRITE_UP))
        return ERROR_ACCESS_DENIED;

    LUID change_notify;
    if (!LookupPrivilegeValueW(NULL, L"SeChangeNotifyPrivilege", &change_notify))
        return GetLastError();
    TOKEN_PRIVILEGES *privileges = token_information(token, TokenPrivileges);
    if (!privileges)
        return GetLastError();
    BOOL correct_privileges = privileges->PrivilegeCount == 1 &&
        privileges->Privileges[0].Luid.LowPart == change_notify.LowPart &&
        privileges->Privileges[0].Luid.HighPart == change_notify.HighPart;
    LocalFree(privileges);
    return correct_privileges ? ERROR_SUCCESS : ERROR_ACCESS_DENIED;
}

static DWORD make_desktop(LPCWSTR user, PWSTR desktop_path, size_t capacity,
                          DeckLabRestrictedStation *station)
{
    BYTE random[16];
    if (BCryptGenRandom(NULL, random, sizeof(random), BCRYPT_USE_SYSTEM_PREFERRED_RNG) != 0)
        return ERROR_GEN_FAILURE;
    wchar_t name[9 + 2 * sizeof(random) + 1] = L"DeckLabW-";
    static const wchar_t hex[] = L"0123456789abcdef";
    for (size_t i = 0; i < sizeof(random); i++) {
        name[9 + 2 * i] = hex[random[i] >> 4];
        name[9 + 2 * i + 1] = hex[random[i] & 15];
    }
    if (swprintf(desktop_path, capacity, L"%ls\\DeckLab", name) < 0)
        return ERROR_INSUFFICIENT_BUFFER;

    wchar_t sddl[256];
    swprintf(sddl, ARRAYSIZE(sddl), L"D:P(A;;GA;;;SY)(A;;GA;;;%ls)S:(ML;;NW;;;ME)", user);
    PSECURITY_DESCRIPTOR descriptor;
    if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(sddl, SDDL_REVISION_1, &descriptor, NULL))
        return GetLastError();

    DWORD error;
    SECURITY_ATTRIBUTES security = {sizeof(security), descriptor, FALSE};
    HWINSTA original_station = GetProcessWindowStation();
    if (!original_station) {
        error = GetLastError();
        goto done;
    }
    SetLastError(ERROR_SUCCESS);
    station->window_station = CreateWindowStationW(name, CWF_CREATE_ONLY, GENERIC_ALL, &security);
    error = GetLastError();
    if (!station->window_station || error == ERROR_ALREADY_EXISTS)
        goto done;
    if (!SetProcessWindowStation(station->window_station)) {
        error = GetLastError();
        goto done;
    }

    station->desktop = CreateDesktopW(L"DeckLab", NULL, NULL, 0,
                                      DESKTOP_CREATEWINDOW | READ_CONTROL | WRITE_DAC, &security);
    error = station->desktop ? ERROR_SUCCESS : GetLastError();
    if (!SetProcessWindowStation(original_station))
        error = GetLastError();
done:
    LocalFree(descriptor);
    return error;
}

static BOOL absolute_drive_path(PCWSTR path)
{
    return path && path[0] && ((path[0] >= L'A' && path[0] <= L'Z') ||
                              (path[0] >= L'a' && path[0] <= L'z')) &&
           path[1] == L':' && path[2] == L'\\';
}

DWORD DeckLabStartRestrictedStation(
    PCWSTR image, PWSTR command_line, PCWSTR directory, LPVOID environment,
    DeckLabRestrictedStation *station)
{
    if (!station)
        return ERROR_INVALID_PARAMETER;
    ZeroMemory(station, sizeof(*station));
    if (!absolute_drive_path(image) || !absolute_drive_path(directory) || !command_line || !*command_line)
        return ERROR_INVALID_PARAMETER;

    HANDLE original = NULL, restricted = NULL, child_token = NULL;
    TOKEN_USER *user = NULL;
    LPWSTR user_text = NULL;
    PROCESS_INFORMATION child = {0};
    STARTUPINFOW startup = {0};
    DWORD error, session, size;
    BOOL eligible;
    if (!OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY | TOKEN_DUPLICATE | TOKEN_ADJUST_DEFAULT |
                         TOKEN_ASSIGN_PRIMARY, &original))
        return GetLastError();
    error = current_policy(original, &eligible);
    if (error)
        goto done;
    if (!eligible) {
        error = ERROR_NOT_SUPPORTED;
        goto done;
    }
    user = token_information(original, TokenUser);
    if (!user || !ConvertSidToStringSidW(user->User.Sid, &user_text) ||
            !GetTokenInformation(original, TokenSessionId, &session, sizeof(session), &size)) {
        error = GetLastError();
        goto done;
    }
    if (IsWellKnownSid(user->User.Sid, WinLocalSystemSid)) {
        error = ERROR_NOT_SUPPORTED;
        goto done;
    }

    error = prepare_token(original, user->User.Sid, user_text, &restricted);
    if (error)
        goto done;
    error = verify_token(restricted, user->User.Sid, session);
    if (error)
        goto done;

    wchar_t desktop_path[64];
    error = make_desktop(user_text, desktop_path, ARRAYSIZE(desktop_path), station);
    if (error)
        goto done;

    startup.cb = sizeof(startup);
    startup.lpDesktop = desktop_path;
    if (!CreateProcessAsUserW(restricted, image, command_line, NULL, NULL, FALSE,
            CREATE_SUSPENDED | DETACHED_PROCESS | CREATE_UNICODE_ENVIRONMENT, environment, directory,
            &startup, &child) ||
            !OpenProcessToken(child.hProcess, TOKEN_QUERY, &child_token)) {
        error = GetLastError();
        goto done;
    }
    error = verify_token(child_token, user->User.Sid, session);
    if (error)
        goto done;
    if (ResumeThread(child.hThread) == (DWORD)-1) {
        error = GetLastError();
        goto done;
    }

    station->process = child.hProcess;
    child.hProcess = NULL;
done:
    if (child_token)
        CloseHandle(child_token);
    if (child.hProcess) {
        // A child that fails verification is still suspended.
        TerminateProcess(child.hProcess, error);
        CloseHandle(child.hProcess);
    }
    if (child.hThread)
        CloseHandle(child.hThread);
    if (restricted)
        CloseHandle(restricted);
    CloseHandle(original);
    LocalFree(user);
    LocalFree(user_text);
    if (error)
        DeckLabCloseRestrictedStation(station);
    return error;
}

void DeckLabCloseRestrictedStation(DeckLabRestrictedStation *station)
{
    if (!station)
        return;
    if (station->process)
        CloseHandle(station->process);
    if (station->desktop)
        CloseDesktop(station->desktop);
    if (station->window_station)
        CloseWindowStation(station->window_station);
    ZeroMemory(station, sizeof(*station));
}
