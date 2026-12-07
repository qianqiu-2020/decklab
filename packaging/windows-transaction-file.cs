// Move verified installation files relative to pinned local directory handles.
using System;
using System.Collections.Generic;
using System.ComponentModel;
using System.IO;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.RegularExpressions;
using Microsoft.Win32.SafeHandles;

public static class MigrationFile
{
    const uint ReadData = 0x0001, AddFile = 0x0002, Traverse = 0x0020, ReadAttributes = 0x0080;
    const uint Delete = 0x00010000, Synchronize = 0x00100000;
    const uint ShareRead = 1, ShareReadWrite = 3, OpenExisting = 3;
    const uint OpenReparsePoint = 0x00200000, BackupSemantics = 0x02000000;
    const uint DirectoryFile = 1, NonDirectoryFile = 0x40, Synchronous = 0x20;
    const uint ReadOnly = 1, Directory = 0x10, Device = 0x40, ReparsePoint = 0x400;
    const uint CaseInsensitive = 0x40, DontReparse = 0x1000;
    const int MaxInventoryBytes = 8 * 1024 * 1024;

    [StructLayout(LayoutKind.Sequential)]
    struct HandleInfo
    {
        public uint Attributes;
        public System.Runtime.InteropServices.ComTypes.FILETIME Creation, Access, Write;
        public uint VolumeSerial, SizeHigh, SizeLow, Links, IndexHigh, IndexLow;
    }

    [StructLayout(LayoutKind.Sequential)]
    struct UnicodeString { public ushort Length, MaximumLength; public IntPtr Buffer; }

    [StructLayout(LayoutKind.Sequential)]
    struct ObjectAttributes
    {
        public uint Length;
        public IntPtr Root, Name;
        public uint Attributes;
        public IntPtr Security, Quality;
    }

    [StructLayout(LayoutKind.Sequential)]
    struct IoStatus { public IntPtr Status, Information; }

    [StructLayout(LayoutKind.Sequential)]
    struct RenameHeader
    {
        public byte Replace;
        public IntPtr Root;
        public uint Length;
        public ushort FirstCharacter;
    }

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true, ExactSpelling = true)]
    static extern SafeFileHandle CreateFileW(string path, uint access, uint share, IntPtr security,
                                             uint disposition, uint flags, IntPtr template);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
    static extern uint GetDriveTypeW(string root);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern uint GetFileType(SafeFileHandle file);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool GetFileInformationByHandle(SafeFileHandle file, out HandleInfo info);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true, ExactSpelling = true)]
    static extern bool GetVolumeInformationByHandleW(SafeFileHandle file, IntPtr volume, uint volumeSize,
        out uint serial, out uint maximumComponent, out uint flags, StringBuilder filesystem, uint filesystemSize);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true, ExactSpelling = true)]
    static extern uint GetFinalPathNameByHandleW(SafeFileHandle handle, StringBuilder path, uint size, uint flags);

    [DllImport("ntdll.dll", ExactSpelling = true)]
    static extern int NtOpenFile(out SafeFileHandle file, uint access, ref ObjectAttributes attributes,
                                 out IoStatus status, uint share, uint options);
    [DllImport("ntdll.dll", ExactSpelling = true)]
    static extern int NtCreateFile(out SafeFileHandle file, uint access, ref ObjectAttributes attributes,
        out IoStatus status, IntPtr allocation, uint fileAttributes, uint share, uint disposition,
        uint options, IntPtr extendedAttributes, uint extendedSize);
    [DllImport("ntdll.dll", ExactSpelling = true)]
    static extern int NtSetInformationFile(SafeFileHandle file, out IoStatus status,
                                           IntPtr information, uint size, int informationClass);
    [DllImport("ntdll.dll", ExactSpelling = true)]
    static extern uint RtlNtStatusToDosError(int status);

    static void WinError(string operation, int code)
    {
        Win32Exception cause = new Win32Exception(code);
        throw new IOException(operation + " (" + code + "): " + cause.Message, cause);
    }

    static void NtError(string operation, int status)
    {
        if (status < 0) WinError(operation, (int)RtlNtStatusToDosError(status));
    }

    static string[] Components(string input)
    {
        if (String.IsNullOrEmpty(input)) throw new ArgumentException("Missing local file path");
        string path = input.Replace('/', '\\');
        if (path.Length < 4 || path[1] != ':' || path[2] != '\\' ||
            !((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')))
            throw new ArgumentException("Expected a drive-rooted local path");
        string[] names = path.Substring(3).Split('\\');
        foreach (string name in names)
        {
            if (name.Length == 0 || name.Length > 255 || name.EndsWith(".", StringComparison.Ordinal) ||
                name.EndsWith(" ", StringComparison.Ordinal) || name.IndexOfAny("<>:\"|?*".ToCharArray()) >= 0 ||
                Regex.IsMatch(name, @"[\x00-\x1f]") ||
                Regex.IsMatch(name, @"^(CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|COM[1-9\u00B9\u00B2\u00B3]|LPT[1-9\u00B9\u00B2\u00B3])(?:\.|$)",
                              RegexOptions.IgnoreCase | RegexOptions.CultureInvariant))
                throw new ArgumentException("Invalid file path component");
        }
        return names;
    }

    static HandleInfo Inspect(SafeFileHandle file, bool directory)
    {
        HandleInfo info;
        if (!GetFileInformationByHandle(file, out info))
            WinError("Inspect file handle", Marshal.GetLastWin32Error());
        if (GetFileType(file) != 1 || (info.Attributes & (ReparsePoint | Device)) != 0 ||
            (((info.Attributes & Directory) != 0) != directory) || (!directory && info.Links != 1))
            throw new IOException("Expected a local directory or single-link regular file without redirection");
        return info;
    }

    static SafeFileHandle Child(SafeFileHandle parent, string leaf, bool directory, uint extra,
                                bool create = false, bool shareRead = false)
    {
        IntPtr text = Marshal.StringToHGlobalUni(leaf);
        IntPtr name = IntPtr.Zero;
        try
        {
            int bytes = checked(leaf.Length * 2);
            UnicodeString value = new UnicodeString();
            value.Length = (ushort)bytes;
            value.MaximumLength = (ushort)(bytes + 2);
            value.Buffer = text;
            name = Marshal.AllocHGlobal(Marshal.SizeOf(typeof(UnicodeString)));
            Marshal.StructureToPtr(value, name, false);
            ObjectAttributes attr = new ObjectAttributes();
            attr.Length = (uint)Marshal.SizeOf(typeof(ObjectAttributes));
            attr.Root = parent.DangerousGetHandle();
            attr.Name = name;
            attr.Attributes = CaseInsensitive | DontReparse;
            SafeFileHandle child;
            IoStatus ios;
            uint access = ReadAttributes | Synchronize | extra | (directory ? Traverse : ReadData);
            uint options = OpenReparsePoint | Synchronous | (directory ? DirectoryFile : NonDirectoryFile);
            int status;
            if (create)
            {
                // FILE_CREATE, FILE_WRITE_THROUGH. No existing name is opened.
                status = NtCreateFile(out child, access, ref attr, out ios, IntPtr.Zero, 0x80, 0, 2,
                                      options | 2, IntPtr.Zero, 0);
            }
            else
                status = NtOpenFile(out child, access, ref attr, out ios,
                                    directory ? ShareReadWrite : shareRead ? ShareRead : 0, options);
            GC.KeepAlive(parent);
            if (status < 0)
            {
                if (child != null) child.Dispose();
                NtError("Open " + leaf, status);
            }
            try { Inspect(child, directory); return child; }
            catch { child.Dispose(); throw; }
        }
        finally
        {
            if (name != IntPtr.Zero) Marshal.FreeHGlobal(name);
            Marshal.FreeHGlobal(text);
        }
    }

    sealed class PinnedParent : IDisposable
    {
        readonly List<SafeFileHandle> directories = new List<SafeFileHandle>();
        public readonly string Leaf, Volume;
        public SafeFileHandle Handle { get { return directories[directories.Count - 1]; } }

        public PinnedParent(string path, bool destination)
        {
            string[] names = Components(path);
            string root = Char.ToUpperInvariant(path[0]) + @":\";
            uint kind = GetDriveTypeW(root);
            if (kind != 2 && kind != 3 && kind != 6) throw new IOException("Expected a local disk");
            Leaf = names[names.Length - 1];
            try
            {
                uint rootAccess = ReadAttributes | Traverse | Synchronize;
                if (destination && names.Length == 1) rootAccess |= AddFile;
                SafeFileHandle h = CreateFileW(@"\\?\" + root, rootAccess, ShareReadWrite, IntPtr.Zero,
                                               OpenExisting, BackupSemantics | OpenReparsePoint, IntPtr.Zero);
                if (h.IsInvalid)
                {
                    int error = Marshal.GetLastWin32Error();
                    h.Dispose();
                    WinError("Open local volume root", error);
                }
                directories.Add(h);
                Inspect(h, true);
                StringBuilder filesystem = new StringBuilder(64);
                uint serial, maximumComponent, volumeFlags;
                if (!GetVolumeInformationByHandleW(h, IntPtr.Zero, 0, out serial, out maximumComponent,
                                                   out volumeFlags, filesystem, (uint)filesystem.Capacity))
                    WinError("Read filesystem identity", Marshal.GetLastWin32Error());
                if (!String.Equals(filesystem.ToString(), "NTFS", StringComparison.OrdinalIgnoreCase))
                    throw new IOException("Expected NTFS");
                StringBuilder volume = new StringBuilder(128);
                uint length = GetFinalPathNameByHandleW(h, volume, (uint)volume.Capacity, 1);
                if (length == 0) WinError("Resolve local volume root", Marshal.GetLastWin32Error());
                Volume = volume.ToString();
                const string prefix = @"\\?\Volume{";
                Guid guid;
                if (length >= volume.Capacity || !Volume.StartsWith(prefix, StringComparison.OrdinalIgnoreCase) ||
                    !Volume.EndsWith(@"}\", StringComparison.Ordinal) ||
                    !Guid.TryParseExact(Volume.Substring(prefix.Length, Volume.Length-prefix.Length-2), "D", out guid))
                    throw new IOException("Expected an unredirected volume root");
                for (int i = 0; i < names.Length - 1; i++)
                    directories.Add(Child(Handle, names[i], true,
                        destination && i == names.Length - 2 ? AddFile : 0));
            }
            catch { Dispose(); throw; }
        }

        public void Dispose()
        {
            for (int i = directories.Count - 1; i >= 0; i--) directories[i].Dispose();
            directories.Clear();
        }
    }

    static void Verify(FileStream stream, string sha256)
    {
        if (sha256 == null || !Regex.IsMatch(sha256, @"\A[0-9a-fA-F]{64}\z"))
            throw new ArgumentException("Invalid expected SHA-256");
        HandleInfo before = Inspect(stream.SafeFileHandle, false);
        if ((before.Attributes & ReadOnly) != 0) throw new IOException("Read-only migration source");
        byte[] actual;
        using (SHA256 hash = SHA256.Create()) actual = hash.ComputeHash(stream);
        if (!String.Equals(BitConverter.ToString(actual).Replace("-", ""), sha256, StringComparison.OrdinalIgnoreCase))
            throw new IOException("Migration file SHA-256 differs");
        Inspect(stream.SafeFileHandle, false);
    }

    public static void Check(string path, string sha256)
    {
        using (PinnedParent parent = new PinnedParent(path, false))
        using (SafeFileHandle file = Child(parent.Handle, parent.Leaf, false, Delete))
        using (FileStream stream = new FileStream(file, FileAccess.Read))
            Verify(stream, sha256);
    }

    public static void CheckRetained(string path, string sha256)
    {
        using (PinnedParent parent = new PinnedParent(path, false))
        using (SafeFileHandle file = Child(parent.Handle, parent.Leaf, false, 0, shareRead: true))
        using (FileStream stream = new FileStream(file, FileAccess.Read))
            Verify(stream, sha256);
    }

    public static byte[] Read(string path)
    {
        using (PinnedParent parent = new PinnedParent(path, false))
        using (SafeFileHandle file = Child(parent.Handle, parent.Leaf, false, 0))
        using (FileStream stream = new FileStream(file, FileAccess.Read))
        {
            long size = stream.Length;
            if (size < 0 || size > MaxInventoryBytes) throw new IOException("Inventory exceeds 8 MiB");
            byte[] data = new byte[(int)size];
            int offset = 0;
            while (offset < data.Length)
            {
                int count = stream.Read(data, offset, data.Length - offset);
                if (count == 0) throw new EndOfStreamException("Inventory truncated");
                offset += count;
            }
            if (stream.ReadByte() != -1) throw new IOException("Inventory grew during read");
            return data;
        }
    }

    static void Rename(SafeFileHandle file, PinnedParent to)
    {
        // Also reject names that already denote this file through an 8.3 alias.
        // The final NTFS rename separately forbids replacement if a new name races in.
        try
        {
            using (SafeFileHandle exists = Child(to.Handle, to.Leaf, false, 0))
                throw new IOException("Destination already exists");
        }
        catch (IOException e)
        {
            Win32Exception cause = e.InnerException as Win32Exception;
            if (cause == null || cause.NativeErrorCode != 2) throw;
        }
        byte[] leaf = Encoding.Unicode.GetBytes(to.Leaf);
        int offset = Marshal.OffsetOf(typeof(RenameHeader), "FirstCharacter").ToInt32();
        int size = Math.Max(Marshal.SizeOf(typeof(RenameHeader)), checked(offset + leaf.Length));
        IntPtr buffer = Marshal.AllocHGlobal(size);
        try
        {
            RenameHeader header = new RenameHeader();
            header.Root = to.Handle.DangerousGetHandle();
            header.Length = (uint)leaf.Length;
            Marshal.StructureToPtr(header, buffer, false);
            Marshal.Copy(leaf, 0, IntPtr.Add(buffer, offset), leaf.Length);
            IoStatus ios;
            // FileRenameInformation with ReplaceIfExists = FALSE.
            NtError("Move without replacement", NtSetInformationFile(file, out ios, buffer, (uint)size, 10));
            GC.KeepAlive(to);
        }
        finally { Marshal.FreeHGlobal(buffer); }
    }

    static void DeleteOnClose(SafeFileHandle file)
    {
        IntPtr disposition = Marshal.AllocHGlobal(1);
        try
        {
            Marshal.WriteByte(disposition, 1);
            IoStatus ios;
            // FileDispositionInformation unlinks the single name on last close.
            NtError("Remove verified file", NtSetInformationFile(file, out ios, disposition, 1, 13));
        }
        finally { Marshal.FreeHGlobal(disposition); }
    }

    public static void Move(string source, string destination, string sha256)
    {
        using (PinnedParent from = new PinnedParent(source, false))
        using (PinnedParent to = new PinnedParent(destination, true))
        {
            if (!String.Equals(from.Volume, to.Volume, StringComparison.OrdinalIgnoreCase))
                throw new IOException("Migration requires a single NTFS volume");
            if (String.Equals(source.Replace('/', '\\'), destination.Replace('/', '\\'), StringComparison.OrdinalIgnoreCase))
                throw new IOException("Migration source and destination must differ");
            using (SafeFileHandle file = Child(from.Handle, from.Leaf, false, Delete))
            using (FileStream stream = new FileStream(file, FileAccess.Read))
            {
                Verify(stream, sha256);
                Rename(file, to);
            }
        }
    }

    public static void Remove(string path, string sha256)
    {
        using (PinnedParent parent = new PinnedParent(path, false))
        using (SafeFileHandle file = Child(parent.Handle, parent.Leaf, false, Delete))
        using (FileStream stream = new FileStream(file, FileAccess.Read))
        {
            Verify(stream, sha256);
            DeleteOnClose(file);
        }
    }

    public static void WriteNew(string path, byte[] bytes)
    {
        if (bytes == null || bytes.Length > MaxInventoryBytes)
            throw new ArgumentException("Missing marker bytes or marker exceeds 8 MiB");
        using (PinnedParent parent = new PinnedParent(path, true))
        using (SafeFileHandle file = Child(parent.Handle, ".decklab-marker-" + Guid.NewGuid().ToString("N"),
                                           false, AddFile | Delete, true))
        using (FileStream stream = new FileStream(file, FileAccess.Write))
        {
            try
            {
                stream.Write(bytes, 0, bytes.Length);
                stream.Flush(true);
                Rename(file, parent);
            }
            catch
            {
                DeleteOnClose(file);
                throw;
            }
        }
    }

}
