# Handoff — TUI input & resize over `/command`

Block: §1 "TUI input & resize commands: `send_key`, `type_text`, and `resize`
over `/command`". **In progress, over budget** — verify reports 424 added
non-blank lines (max 300), so this is a handoff, not a finished item.

## What landed

The engine half of the feature is complete and wired end to end through
`POST /command`; what is missing is documentation, a `TASKS.md` tick, and an
integration test over the socket.

- `internal/engine/input.go` (new) — `InputEvent` queue:
  - `QueueInput(event) bool` appends and notifies (`"input"`), rejecting at
    `input_queue_max` (256) so a flooding harness gets a rejection instead of an
    unbounded backlog the TUI replays later.
  - `DrainInput()` empties the queue; only the TUI render goroutine calls it,
    which is what keeps composer and geometry mutations on the goroutine that
    owns them.
  - `cmdInput` / `inputEventFromCommand` / `send_key` validation against
    `NamedInputKeys`, the single vocabulary shared with the TUI parser.
- `internal/engine/types.go` — `Command.Key/Text/Width/Height`, `InputKind`,
  `InputEvent`, `input_queue_max`.
- `internal/engine/engine.go` — `input_queue` field and the
  `send_key`/`type_text`/`resize` dispatch cases.
- `internal/tui/input.go` (new) — `App.ApplyInput() (applied, quit, full_redraw)`
  drains the queue and replays events through `HandleKey`, so synthetic input and
  real keystrokes share one path; typed text expands to one rune event per
  printable character (newline → `ctrl+j`, tab → `tab`, control bytes dropped).
- `internal/tui/terminal.go` — `syncSyntheticInput` on both the update and the
  tick path (the update channel is bounded and drops during a streaming flood,
  which would otherwise strand a queued key), `tickDraw` extracted to stay under
  `function-length-max`, and `screenDiffer.reset()` plus a `force_full` flag so a
  remote resize repaints from scratch even when the row count is unchanged.
- Tests: `internal/engine/input_test.go` (queueing, argument validation, cap,
  subscriber notify) and `internal/tui/input_test.go` (typing, cursor moves, a
  full `/tasks` + Enter round trip, resize geometry, synthetic Ctrl+Q quit, text
  expansion).

`go test ./...` passes; `go vet` is clean on the touched packages. No server or
`cmd/hex` changes were needed: `/command` already dispatches through
`engine.DispatchCommand`, so the interactive control socket serves these actions
as soon as the TUI drains (which it now does whenever frame recording is on).

## Next steps

1. **USAGE.md** — document `send_key`, `type_text`, and `resize` under the TUI
   control socket section: the accepted key vocabulary (`engine.NamedInputKeys`,
   listed as a single line of names), that `type_text` types literally into the
   composer, that `resize` changes the geometry the next frame is laid out for,
   and that the queue rejects past 256 pending events. Also note the queue is
   drained at least every `anim_frame_interval` (50 ms) so the commands can be
   used to reproduce a frame deterministically and then read `GET /frames`.
2. **TASKS.md** — tick the §1 item when the docs land (the working tree is
   currently over budget, so the tick was deliberately left undone).
3. **Socket-level integration test** in `internal/server/server_test.go`:
   start `Server` on a test listener with a real `*tui.App` draining in a
   goroutine (or call `ApplyInput` from the test), `POST /command` with
   `send_key`/`type_text`/`resize` through `NewUnixClient(...).SendCommand`, then
   assert `GET /frames` shows the typed composer text and the resized geometry.
   This is the one behaviour not yet covered by a test.
4. **Optional follow-ups**: a `wheel_up`/`wheel_down` + mouse-drag input action
   (the JSON vocabulary has no mouse kind yet, and `HandleMouse` is what drives
   the todo-row and subagent click targets); a `GET /input` or queue-depth field on
   `/health` if a harness needs to wait for drain instead of sleeping.

## Notes for the next session

- `USAGE.md`'s uncommitted documentation for the *previous* (already committed)
  control-socket work was briefly reverted mid-session and then restored
  verbatim; it is intact on disk and is not part of this block's work. Leave it
  to whoever commits it.
- `TASKS.md` still has an uncommitted edit (the `[x]` ticks from the previous
  commit's work) that I left untouched.
