using System;
using System.Diagnostics;
using System.Runtime.InteropServices;
using System.Threading;
// Deletes the build's environment when GitHub cancels the build. GitHub sends the build process SIGINT, then
// SIGTERM 7.5 s later, and kills it 2.5 s after that. PowerShell runs no script while a command such as
// "bcdock env wait" is running, so this is C#. The runtime calls it before PowerShell's own handler.
// The API key reaches the command through the process environment, never as an argument.
public static class BcDockCancel {
    static PosixSignalRegistration[] signals;
    static string bcdock;
    static volatile string environment;
    static volatile bool sent;
    static int started;

    // Before the environment is created, by name: a cancel can arrive while the create request is on its way.
    public static void Watch(string bcdockPath, string environmentName) {
        bcdock = bcdockPath; environment = environmentName; sent = false; started = 0;
        if (signals == null) signals = new[] { PosixSignalRegistration.Create(PosixSignal.SIGINT, Handle), PosixSignalRegistration.Create(PosixSignal.SIGTERM, Handle) };
    }
    public static void Stop() { environment = null; }

    static void Handle(PosixSignalContext signal) {
        var name = environment;
        if (name == null) return;
        // The second signal must not end the process while the first one's delete is still on its way.
        if (Interlocked.Exchange(ref started, 1) == 1) { signal.Cancel = !sent; return; }
        Console.WriteLine("BCDock: build cancelled, deleting environment " + name);
        while (environment != null) {
            try {
                var start = new ProcessStartInfo(bcdock) { UseShellExecute = false };
                foreach (var a in new[] { "env", "delete", name, "--force" }) start.ArgumentList.Add(a);
                using (var p = Process.Start(start)) { p.WaitForExit(); if (p.ExitCode == 0) { sent = true; return; } }
            }
            catch (Exception e) { Console.WriteLine("BCDock: " + e.Message); }
            Thread.Sleep(300);
        }
    }
}
