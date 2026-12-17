package codexhooks

// ShellParentPID resolves the parent process id of a hook process. The runner
// records it so pane binding can tell the shell that launched Codex apart from
// a shared daemon. It defaults to the platform probe (zero on POSIX);
// parent_windows.go supplies the cmd.exe-aware NtQueryInformationProcess
// probe because cmd.exe stays between the hook and Codex on Windows.
var ShellParentPID func(pid int) int = parentPID
