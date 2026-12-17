package conversationhistory

// OriginOnMachine reports whether an origin with no machine restriction, or a session with no machine identity yet,
// can match; otherwise sameMachine decides canonical and physical aliases.
func OriginOnMachine(originMachine, sessionMachine string, sameMachine func(string, string) bool) bool {
	return originMachine == "" || sessionMachine == "" || sameMachine(originMachine, sessionMachine)
}
