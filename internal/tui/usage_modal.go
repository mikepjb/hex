package tui

import (
	"fmt"
	"strings"

	"hex/internal/engine"
	"hex/internal/usage"
)

// usageModalState is what the usage modal shows: the account allowances read
// from the providers plus this session's own spend. It is held on the App
// rather than in ModalInfo because it is fetched when the modal opens, not
// built with the startup metadata.
type usageModalState struct {
	Accounts []usage.Account
	Loaded   bool
	// Error is why the accounts could not be read at all; a single provider's
	// problem is an Account.Problem and renders on that provider's own line.
	Error string
}

// usageModalContent renders the allowance list and the session's own token
// spend. A fetch still in flight reads as loading rather than as an empty list:
// the two are indistinguishable to a user otherwise, and only one of them means
// "no provider publishes a balance".
func (app *App) usageModalContent(snap engine.StateSnapshot) (string, []string, int) {
	lines := app.usageAccountLines()
	lines = append(lines, "", sessionUsageLine(snap.Session.Usage))
	return "Allowance & Usage", lines, 0
}

// usageAccountLines is the provider half of the modal.
func (app *App) usageAccountLines() []string {
	state := app.usageState()
	switch {
	case state.Error != "":
		return []string{state.Error}
	case !state.Loaded:
		return []string{"Reading allowances..."}
	case len(state.Accounts) == 0:
		return []string{"No provider publishes a remaining allowance."}
	}
	lines := make([]string, 0, len(state.Accounts))
	for _, account := range state.Accounts {
		lines = append(lines, account.Lines()...)
	}
	return lines
}

// sessionUsageLine summarises what this session has spent, which is the half of
// "usage" that needs no network: the provider's balance is the account, and
// this is what the account has been charged for the conversation on screen.
func sessionUsageLine(session_usage engine.SessionUsage) string {
	var out strings.Builder
	out.WriteString("this session: ")
	fmt.Fprintf(&out, "%s in / %s out",
		formatTokens(session_usage.TotalInputTokens),
		formatTokens(session_usage.TotalOutputTokens),
	)
	if session_usage.CostUSD > 0 {
		fmt.Fprintf(&out, " · $%.2f", session_usage.CostUSD)
	}
	if session_usage.ContextWindow > 0 {
		fmt.Fprintf(&out, " · context %s/%s",
			formatTokens(session_usage.ContextTokens),
			formatTokens(session_usage.ContextWindow),
		)
	}
	return out.String()
}

// refreshUsage reads the allowances in the background and republishes them when
// they arrive. The read is a network call per provider, so it must not happen
// on the UI goroutine: the modal opens immediately showing "Reading...", and
// the state lands on the App when the fetch returns.
func (app *App) refreshUsage() {
	info := app.getModalInfo()
	if info.FetchUsage == nil {
		app.usage_state = usageModalState{Loaded: true}
		return
	}
	app.usage_state = usageModalState{}
	go func() {
		accounts, err := info.FetchUsage()
		app.setUsageState(usageModalState{Accounts: accounts, Error: errText(err), Loaded: true})
	}()
}

// setUsageState publishes a finished allowance read and redraws, which is what
// turns the loading line into the list.
func (app *App) setUsageState(state usageModalState) {
	app.usage_mu.Lock()
	app.usage_state = state
	app.usage_mu.Unlock()
	app.notifyRedraw()
}

// usageState is the modal's current allowance state under the lock, safe to
// call from the render path while a fetch is landing.
func (app *App) usageState() usageModalState {
	app.usage_mu.RLock()
	defer app.usage_mu.RUnlock()
	return app.usage_state
}

// errText turns a fetch failure into the one line the modal shows, and "" for a
// success so the caller does not need a branch of its own.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return "could not read allowances: " + err.Error()
}
