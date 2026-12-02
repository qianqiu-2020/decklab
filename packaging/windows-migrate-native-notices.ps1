#Requires -Version 5.1
param(
    [Parameter(Mandatory)][ValidateSet('Snapshot','Commit')][string]$Phase,
    [Parameter(Mandatory)][string]$InstallDir,
    [Parameter(Mandatory)][string]$ArchiveSHA256
)
$ErrorActionPreference = 'Stop'
$manifest = Join-Path $PSScriptRoot 'old-notice-bundle.json'
$result = Join-Path $PSScriptRoot 'notice-migration-result.txt'

# Hold each ancestor open without write/delete sharing while using the leaf.
# Hash and dispose the same file handle. A rename or junction cannot redirect a later path delete.
Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.ComponentModel;
using System.IO;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using Microsoft.Win32.SafeHandles;

public static class NoticeFile {
    [DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
    static extern SafeFileHandle CreateFile(string path, uint access, uint share, IntPtr sa,
        uint disposition, uint flags, IntPtr template);
    [DllImport("kernel32.dll", SetLastError=true)]
    static extern bool GetFileInformationByHandle(SafeFileHandle file, out Info info);
    [DllImport("kernel32.dll", SetLastError=true)]
    static extern bool SetFileInformationByHandle(SafeFileHandle file, int infoClass, ref byte value, uint size);
    [StructLayout(LayoutKind.Sequential)]
    struct Info {
        public uint Attributes;
        public System.Runtime.InteropServices.ComTypes.FILETIME Created, Accessed, Written;
        public uint Volume, SizeHigh, SizeLow, Links, IndexHigh, IndexLow;
    }

    static SafeFileHandle Open(string path, uint access, bool directory) {
        const uint openReparsePoint = 0x00200000, backupSemantics = 0x02000000;
        var h = CreateFile(path, access, 1, IntPtr.Zero, 3, openReparsePoint | backupSemantics, IntPtr.Zero);
        if (h.IsInvalid) { int error = Marshal.GetLastWin32Error(); h.Dispose(); throw new Win32Exception(error); }
        Info info;
        if (!GetFileInformationByHandle(h, out info) || (info.Attributes & (0x400 | 0x40)) != 0 ||
            ((info.Attributes & 0x10) != 0) != directory || (!directory && info.Links != 1)) {
            h.Dispose();
            throw new IOException("Redirected, multiply linked or unexpected object");
        }
        return h;
    }

    static T Use<T>(string path, bool remove, Func<FileStream,T> action) {
        path = Path.GetFullPath(path);
        string root = Path.GetPathRoot(path);
        if (root.Length != 3 || root[1] != ':') throw new IOException("Requires a local drive path");
        var held = new Stack<SafeFileHandle>();
        try {
            var parents = new Stack<string>();
            for (string d = Path.GetDirectoryName(path); d != null; d = Path.GetDirectoryName(d))
                parents.Push(d);
            while (parents.Count != 0) held.Push(Open(parents.Pop(), 0x81, true));
            using (var h = Open(path, 0x80000000u | (remove ? 0x10000u : 0u), false))
            using (var input = new FileStream(h, FileAccess.Read)) return action(input);
        } finally {
            while (held.Count != 0) held.Pop().Dispose();
        }
    }

    public static byte[] Read(string path) {
        return Use(path, false, input => {
            if (input.Length > 8*1024*1024) throw new IOException("Oversized JSON file");
            using (var reader = new BinaryReader(input))
                return reader.ReadBytes(checked((int)input.Length));
        });
    }

    static string Digest(Stream input) {
        using (var sha = SHA256.Create()) return BitConverter.ToString(sha.ComputeHash(input)).Replace("-", "");
    }
    public static string HashBytes(byte[] data) {
        using (var stream = new MemoryStream(data)) return Digest(stream);
    }
    public static string HashFile(string path) { return Use(path, false, Digest); }
    public static bool RemoveIfMatching(string path, string expected) {
        return Use(path, true, input => {
            if (!Digest(input).Equals(expected, StringComparison.OrdinalIgnoreCase)) return false;
            byte deleteFile = 1; // FILE_DISPOSITION_INFO.DeleteFile
            if (!SetFileInformationByHandle(input.SafeFileHandle, 4, ref deleteFile, 1))
                throw new Win32Exception(Marshal.GetLastWin32Error());
            return true;
        });
    }
}
'@

function Read-JsonBytes([byte[]]$Bytes) {
    [Text.Encoding]::UTF8.GetString($Bytes).TrimStart([char]0xfeff) | ConvertFrom-Json
}

if ($Phase -eq 'Snapshot') {
    # Capture ownership before Inno replaces bundle-manifest.json. The temp file is local to this Setup.
    $bytes = [NoticeFile]::Read((Join-Path $InstallDir 'bundle-manifest.json'))
    $old = Read-JsonBytes $bytes
    if ($old.schema -eq 1 -and $old.scope -eq 'complete-distribution-files' -and
        $old.files.PSObject.Properties['third-party/native-source/inventory.json']) {
        [IO.File]::WriteAllBytes($manifest, $bytes)
    }
    exit 0
}

if ($ArchiveSHA256 -notmatch '^[0-9a-fA-F]{64}$') { throw 'Invalid installer archive digest' }
if ([NoticeFile]::HashFile((Join-Path $InstallDir 'third-party/native-source.zip')) -ne $ArchiveSHA256) {
    throw 'Installed notice archive does not match Setup'
}
$old = Read-JsonBytes ([IO.File]::ReadAllBytes($manifest))
if ($old.schema -ne 1 -or $old.scope -ne 'complete-distribution-files') { throw 'Unknown previous inventory' }
# Exact reviewed catalogs. Full-to-station upgrades still validate the old desktop catalog.
$catalogs = [ordered]@{
    'third-party/native-source/' = 'a20d92f7de96c8ac7a30fa7f352e2444f0da9bbc4f90e11d63eeb76cd3ae0273'
    'third-party/native-source/desktop/' = 'ae6aeefe705de7d76c4283f88063acc133910c60812703c639aaf7f1c285651f'
}
$removed = 0
$kept = 0
$skippedCatalogs = 0
foreach ($prefix in $catalogs.Keys) {
    $catalogName = $prefix + 'inventory.json'
    $catalogEntry = $old.files.PSObject.Properties[$catalogName]
    if (!$catalogEntry) { continue }
    $pinned = $catalogs[$prefix]
    try {
        if ($catalogEntry.Value.sha256 -ne $pinned) { throw 'Unowned catalog' }
        $catalogBytes = [NoticeFile]::Read((Join-Path $InstallDir $catalogName))
        if ([NoticeFile]::HashBytes($catalogBytes) -ne $pinned) { throw 'Modified catalog' }
        $catalog = Read-JsonBytes $catalogBytes
    } catch {
        $skippedCatalogs++
        continue
    }
    # Enumerate only names from the hash-pinned catalog. Never enumerate or recursively delete installation trees.
    $files = [ordered]@{}
    foreach ($item in $catalog.files.PSObject.Properties) { $files[$item.Name] = $item.Value }
    $files['inventory.json'] = $pinned
    foreach ($relative in $files.Keys) {
        $name = $prefix + $relative
        $entry = $old.files.PSObject.Properties[$name]
        if (!$entry -or $entry.Name -cne $name -or $entry.Value.sha256 -ne $files[$relative]) { continue }
        try {
            if ([NoticeFile]::RemoveIfMatching((Join-Path $InstallDir $name), $files[$relative])) {
                $removed++
            } else { $kept++ }
        } catch { $kept++ }
    }
}
[IO.File]::WriteAllText($result, "removed=$removed retained-or-missing=$kept skipped-catalogs=$skippedCatalogs")
