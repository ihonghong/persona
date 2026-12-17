package node

// The Windows shell-parent probe (NtQueryInformationProcess over
// PROCESS_BASIC_INFORMATION, because cmd.exe stays between the hook and Codex)
// now lives in agentexec/codex/codexhooks/parent_windows.go. RunCodexHook calls
// codexhooks.ShellParentPID, whose Windows implementation is installed there.
