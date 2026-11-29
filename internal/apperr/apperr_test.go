package apperr

import (
	"errors"
	"fmt"
	"testing"
)

func TestKindSurvivesWrapping(t *testing.T) {
	base := New(Retryable, "sender.Upload", errors.New("connection reset"))
	wrapped := fmt.Errorf("deliver id: %w", base)
	wrapped = Wrap("app.sendOne", wrapped)

	if !Is(wrapped, Retryable) {
		t.Errorf("Retryable kind lost through wrapping: %v", wrapped)
	}
	if Is(wrapped, Permanent) {
		t.Error("should not report Permanent")
	}
	if KindOf(wrapped) != Retryable {
		t.Errorf("KindOf = %s, want Retryable", KindOf(wrapped))
	}
}

func TestErrorChainReadsOutermostFirst(t *testing.T) {
	root := errors.New("certificate signed by unknown authority")
	inner := New(Auth, "avaya.connect", root)
	outer := fmt.Errorf("cycle 42: %w", inner)
	got := outer.Error()
	if got != "cycle 42: avaya.connect: certificate signed by unknown authority" {
		t.Errorf("chain = %q", got)
	}
	if !errors.Is(outer, root) {
		t.Error("errors.Is should still find the root cause")
	}
}

func TestKindOfUnclassified(t *testing.T) {
	if KindOf(errors.New("plain")) != Unknown {
		t.Error("a plain error should be Unknown")
	}
}
