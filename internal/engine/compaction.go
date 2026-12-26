package engine

import "hex/internal/provider"

func (eng *Engine) replayEntriesLocked() []Entry {
	return eng.session.Entries[min(eng.session.ReplayStart, uint64(len(eng.session.Entries))):]
}

func (eng *Engine) compactContextLocked(request *provider.Request) bool {
	base := *request
	base.Messages = nil
	overhead := provider.EstimateRequestTokens(base)
	if overhead+1 >= eng.context_max {
		return false
	}
	trimmed := provider.TrimMessages(request.Messages, eng.context_max-overhead-1)
	entry_count := len(eng.session.Entries)
	boundary := entry_count
	remaining := len(trimmed)
	for index := entry_count - 1; index >= 0; index-- {
		switch eng.session.Entries[index].Kind {
		case EntryUser, EntryAssistant, EntryTool, EntrySubagent, EntryVerify:
			remaining--
		}
		if eng.session.Entries[index].Kind == EntryUser {
			if remaining < 0 && boundary != entry_count {
				break
			}
			boundary = index
		}
	}
	if boundary == entry_count || uint64(boundary) <= eng.session.ReplayStart {
		return false
	}
	base.Messages = buildProviderMessages(eng.session.Entries[boundary:])
	tokens := provider.EstimateRequestTokens(base)
	if tokens >= eng.context_max {
		return false
	}
	eng.session.ReplayStart = uint64(boundary)
	eng.session.Usage.AnchorTokens = 0
	eng.session.Usage.AnchorEntries = 0
	eng.session.Usage.ContextTokens = tokens
	*request = base
	return true
}
