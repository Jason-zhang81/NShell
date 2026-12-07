package app

import (
	"testing"
)

// TestAnswerPromptDoesNotPolluteAnswers guards a real bug: the host-key
// accept flag used to be prepended to the answers array, which made the SSH
// server receive "accept" as the password and every interactive login fail.
func TestAnswerPromptDoesNotPolluteAnswers(t *testing.T) {
	a := &App{prompts: map[string]chan promptAnswer{}}
	ch := make(chan promptAnswer, 1)
	a.prompts["tab1"] = ch

	password := "S3cret!密码"
	if err := a.answerPrompt("tab1", []string{password}, true); err != nil {
		t.Fatalf("answerPrompt: %v", err)
	}
	got := <-ch

	if len(got.answers) != 1 {
		t.Fatalf("answers 长度应为 1，实际 %d: %q", len(got.answers), got.answers)
	}
	if got.answers[0] != password {
		t.Fatalf("密码被污染: 期望 %q，实际 %q", password, got.answers[0])
	}
	if !got.accept {
		t.Error("accept 标记应保留")
	}
}

// TestAnswerPromptReject verifies a rejected host key carries accept=false.
func TestAnswerPromptReject(t *testing.T) {
	a := &App{prompts: map[string]chan promptAnswer{}}
	ch := make(chan promptAnswer, 1)
	a.prompts["tab2"] = ch

	if err := a.answerPrompt("tab2", nil, false); err != nil {
		t.Fatalf("answerPrompt: %v", err)
	}
	got := <-ch
	if got.accept {
		t.Error("拒绝时 accept 应为 false")
	}
	if len(got.answers) != 0 {
		t.Errorf("拒绝时不应有 answers，实际 %q", got.answers)
	}
}

// TestAnswerPromptUnknownTab reports a missing prompt instead of blocking.
func TestAnswerPromptUnknownTab(t *testing.T) {
	a := &App{prompts: map[string]chan promptAnswer{}}
	if err := a.answerPrompt("nope", []string{"x"}, true); err == nil {
		t.Fatal("未知 tab 应返回错误")
	}
}

// TestAnswerPromptMultipleAnswers covers keyboard-interactive prompts, where
// every answer must arrive in order and unmodified.
func TestAnswerPromptMultipleAnswers(t *testing.T) {
	a := &App{prompts: map[string]chan promptAnswer{}}
	ch := make(chan promptAnswer, 1)
	a.prompts["tab3"] = ch

	want := []string{"otp-123456", "second"}
	if err := a.answerPrompt("tab3", want, true); err != nil {
		t.Fatal(err)
	}
	got := <-ch
	if len(got.answers) != len(want) {
		t.Fatalf("answers 数量不符: %q", got.answers)
	}
	for i := range want {
		if got.answers[i] != want[i] {
			t.Errorf("第 %d 个回答被篡改: 期望 %q 实际 %q", i, want[i], got.answers[i])
		}
	}
}
