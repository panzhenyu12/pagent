package hooks

// The verification prompt asks for the last matching event. Never substitute
// that instruction for a first occurrence or a mixed first/last request.
func allowOccurrence(q string) bool {
	return has(q, "最后一次", "末次", "最近一次", "最晚一次", "last ", "latest ") &&
		!has(q, "首次", "第一次", "最早", "初次", "first ", "earliest ")
}
