package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hex/internal/provider"
	"hex/internal/schedule"
)

func TestFileToolsReadWriteEditAndDiff(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}

	write_res := reg.Execute(context.Background(), provider.ToolCall{
		ID:        "1",
		Name:      "write",
		Arguments: `{"path":"hello.go","content":"package main\n\nvar x = 1\n"}`,
	})
	if write_res.IsError || !write_res.Mutated || !strings.Contains(write_res.Diff, "+var x = 1") {
		t.Fatalf("unexpected write result: %+v", write_res)
	}

	edit_res := reg.Execute(context.Background(), provider.ToolCall{
		ID:        "2",
		Name:      "edit",
		Arguments: `{"path":"hello.go","old_string":"var x = 1","new_string":"var x = 2"}`,
	})
	if edit_res.IsError || !edit_res.Mutated ||
		!strings.Contains(edit_res.Diff, "-var x = 1") ||
		!strings.Contains(edit_res.Diff, "+var x = 2") {
		t.Fatalf("unexpected edit result: %+v", edit_res)
	}

	read_res := reg.Execute(context.Background(), provider.ToolCall{
		ID:        "3",
		Name:      "read",
		Arguments: `{"path":"hello.go"}`,
	})
	if read_res.IsError || !strings.Contains(read_res.Output, "var x = 2") {
		t.Fatalf("unexpected read result: %+v", read_res)
	}
}

func TestSearchBashAndTodoTools(t *testing.T) {
	work_dir := t.TempDir()
	alpha_path := filepath.Join(work_dir, "alpha.go")
	if err := os.WriteFile(alpha_path, []byte("hello needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}

	glob_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "glob",
		Arguments: `{"pattern":"*.go"}`,
	})
	if glob_res.IsError || !strings.Contains(glob_res.Output, "alpha.go") {
		t.Fatalf("unexpected glob result: %+v", glob_res)
	}

	grep_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "grep",
		Arguments: `{"pattern":"needle"}`,
	})
	if grep_res.IsError || !strings.Contains(grep_res.Output, "needle") {
		t.Fatalf("unexpected grep result: %+v", grep_res)
	}

	bash_ok := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "bash",
		Arguments: `{"command":"echo sandbox-ok"}`,
	})
	if bash_ok.IsError || strings.TrimSpace(bash_ok.Output) != "sandbox-ok" {
		t.Fatalf("unexpected bash result: %+v", bash_ok)
	}

	bash_blocked := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "bash",
		Arguments: `{"command":"rm -rf /"}`,
	})
	if !bash_blocked.IsError {
		t.Fatalf("expected destructive bash command refused: %+v", bash_blocked)
	}

	todo_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "todo",
		Arguments: `{"items":[{"content":"build step 6","status":"in_progress"}]}`,
	})
	if todo_res.IsError || len(reg.Todos()) != 1 || reg.Todos()[0].Content != "build step 6" {
		t.Fatalf("unexpected todo result: %+v, items=%+v", todo_res, reg.Todos())
	}
}

func TestScheduleChatTools(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := schedule.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg.SetScheduleStore(store)

	create_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "schedule_create",
		Arguments: `{"name":"scan","prompt":"check issues","every":"30m"}`,
	})
	if create_res.IsError || !strings.Contains(create_res.Output, "scan") {
		t.Fatalf("unexpected schedule_create result: %+v", create_res)
	}

	list_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "schedule_list",
		Arguments: `{}`,
	})
	if list_res.IsError || !strings.Contains(list_res.Output, "check issues") {
		t.Fatalf("unexpected schedule_list result: %+v", list_res)
	}

	job_id := store.List()[0].ID
	del_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "schedule_delete",
		Arguments: `{"id":"` + job_id + `"}`,
	})
	if del_res.IsError || len(store.List()) != 0 {
		t.Fatalf("unexpected schedule_delete result: %+v", del_res)
	}
}

func TestTodoToolStatusNormalizationAndSummary(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := reg.Execute(context.Background(), provider.ToolCall{
		Name: "todo",
		Arguments: `{"items":[` +
			`{"content":"read code","status":"pending"},` +
			`{"content":"write fix","status":"in_progress"},` +
			`{"content":"run tests","status":"done"},` +
			`{"content":"probe old api","status":"skipped"}]}`,
	})
	if res.IsError {
		t.Fatalf("unexpected todo error: %+v", res)
	}
	todos := reg.Todos()
	if len(todos) != 4 || todos[2].Status != "completed" || todos[3].Status != "cancelled" {
		t.Fatalf("expected normalized statuses, got %+v", todos)
	}
	for _, want := range []string{"1/4 completed", "1 in progress", "1 pending", "1 cancelled"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("expected %q in output, got %q", want, res.Output)
		}
	}
	invalid := reg.Execute(context.Background(), provider.ToolCall{
		Name: "todo", Arguments: `{"items":[{"content":"mystery","status":"blocked"}]}`,
	})
	if !invalid.IsError || len(reg.Todos()) != 4 {
		t.Fatalf("expected rejected call to keep todos: %+v", invalid)
	}
}

func TestReadSpillPagination(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "spill.txt")
	content := strings.Repeat("a", (8<<10)-1) + "é" + strings.Repeat("b", int(read_bytes_max)-(8<<10)-7) + "\nlast\n"
	if len(content) != int(read_bytes_max) {
		t.Fatalf("fixture size: %d", len(content))
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	line := reg.execRead(fmt.Sprintf(`{"path":%q,"offset":1,"limit":1}`, path))
	if line.IsError || line.Output != "    2|last\n" {
		t.Fatalf("unexpected line page: %+v", line)
	}
	var rebuilt strings.Builder
	for offset := 0; offset < len(content); offset += 8 << 10 {
		page := reg.execRead(fmt.Sprintf(`{"path":%q,"byte_offset":%d,"byte_limit":8192}`, path, offset))
		if page.IsError || len(page.Output) > (8<<10)+3 {
			t.Fatalf("unexpected byte page at %d: error=%v, length=%d", offset, page.IsError, len(page.Output))
		}
		rebuilt.WriteString(page.Output)
	}
	if rebuilt.String() != content {
		t.Fatalf("byte pages did not reconstruct spill (got %d bytes)", rebuilt.Len())
	}
}

// TestCallSummaryNamesRunningWork: a call has to be recognisable before its
// result exists, so the summary is derived from the arguments alone and must
// match the file naming the finished call reports.
func TestCallSummaryNamesRunningWork(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		tool string
		args string
		want string
	}{
		{name: "bash", tool: "bash", args: `{"command":"go test ./..."}`,
			want: "bash go test ./..."},
		{name: "grep", tool: "grep", args: `{"pattern":"needle"}`, want: "grep needle"},
		{name: "glob", tool: "glob", args: `{"pattern":"**/*.go"}`, want: "glob **/*.go"},
		{name: "relative path", tool: "read", args: `{"path":"sub/a.go"}`,
			want: "read sub/a.go"},
		{name: "absolute path", tool: "edit",
			args: fmt.Sprintf(`{"path":%q}`, filepath.Join(work_dir, "b.go")),
			want: "edit b.go"},
		{name: "no arguments", tool: "verify", want: "verify"},
		{name: "unparsed arguments", tool: "bash", args: `{"command":`, want: "bash"},
		{name: "unknown tool", tool: "mystery", want: "mystery"},
	}
	for _, test_case := range cases {
		call := provider.ToolCall{Name: test_case.tool, Arguments: test_case.args}
		if got := reg.CallSummary(call); got != test_case.want {
			t.Fatalf("%s: expected %q, got %q", test_case.name, test_case.want, got)
		}
	}
	// The name a running call shows must agree with the summary it finishes
	// with, so the row does not change wording when the result lands.
	call := provider.ToolCall{
		Name:      "write",
		Arguments: `{"path":"n.go","content":"package main\n"}`,
	}
	finished := reg.Execute(context.Background(), call)
	if got := reg.CallSummary(call); got != finished.Summary {
		t.Fatalf("running summary %q drifts from finished summary %q", got, finished.Summary)
	}
}
