using System;
using System.Diagnostics;
using System.Runtime.InteropServices;

namespace DeckLab.Setup
{
    public static class ProcessLaunch
    {
        private const uint QueryLimitedInformation = 0x1000;
        private const int BasicInformation = 0;
        private const int CommandLineInformation = 60;
        private const int MaximumCommandLineBuffer = 128 * 1024;

        [StructLayout(LayoutKind.Sequential)]
        private struct Basic
        {
            internal IntPtr ExitStatus, Environment, Affinity, Priority, ProcessId, ParentId;
        }

        [StructLayout(LayoutKind.Sequential)]
        private struct UnicodeString
        {
            internal ushort Length, MaximumLength;
            internal IntPtr Buffer;
        }

        public sealed class Launch
        {
            public string CommandLine { get; internal set; }
            public int ParentProcessId { get; internal set; }
        }

        [DllImport("kernel32.dll")]
        private static extern IntPtr OpenProcess(uint access, bool inherit, int pid);

        [DllImport("kernel32.dll")]
        private static extern bool CloseHandle(IntPtr handle);

        [DllImport("ntdll.dll")]
        private static extern int NtQueryInformationProcess(IntPtr handle, int infoClass, IntPtr buffer,
            int size, out int returnedSize);

        public static Launch Read(Process process)
        {
            IntPtr handle = OpenProcess(QueryLimitedInformation, false, process.Id);
            if (handle == IntPtr.Zero) return null;
            IntPtr buffer = IntPtr.Zero;
            try
            {
                buffer = Marshal.AllocHGlobal(MaximumCommandLineBuffer);
                int returned;
                if (NtQueryInformationProcess(handle, BasicInformation, buffer,
                    Marshal.SizeOf(typeof(Basic)), out returned) != 0) return null;
                var basic = (Basic)Marshal.PtrToStructure(buffer, typeof(Basic));
                if (NtQueryInformationProcess(handle, CommandLineInformation, buffer,
                    MaximumCommandLineBuffer, out returned) != 0) return null;
                var command = (UnicodeString)Marshal.PtrToStructure(buffer, typeof(UnicodeString));
                long offset = command.Buffer.ToInt64() - buffer.ToInt64();
                if (command.Length == 0 || (command.Length & 1) != 0 || offset < Marshal.SizeOf(typeof(UnicodeString))
                    || offset + command.Length > returned || returned > MaximumCommandLineBuffer) return null;
                return new Launch {
                    CommandLine = Marshal.PtrToStringUni(command.Buffer, command.Length / 2),
                    ParentProcessId = basic.ParentId.ToInt32()
                };
            }
            finally
            {
                if (buffer != IntPtr.Zero) Marshal.FreeHGlobal(buffer);
                CloseHandle(handle);
            }
        }
    }
}
