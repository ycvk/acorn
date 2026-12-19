package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/ycvk/acorn/core"
)

func TestCountMessagesBillsImagesAtAFixedEstimate(t *testing.T) {
	counter, err := NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	text := schema.UserAgenticMessage("看看这张图")
	plain, err := counter.CountMessages(ctx, []adk.AgenticMessage{text}, nil)
	if err != nil {
		t.Fatal(err)
	}
	withImage := schema.UserAgenticMessage("看看这张图")
	withImage.ContentBlocks = append(withImage.ContentBlocks, schema.NewContentBlock(&schema.UserInputImage{Base64Data: strings.Repeat("A", 1<<20), MIMEType: "image/png"}))
	got, err := counter.CountMessages(ctx, []adk.AgenticMessage{withImage}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain+core.ImageInputTokens {
		t.Fatalf("tokens = %d, want %d text + %d image", got, plain, core.ImageInputTokens)
	}
}

// The counters share one encoder, and a run's middlewares share its counter,
// which remembers what it counted; the race detector checks that counting at
// the same time is safe.
func TestTokenCountersCountAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	text := "数一下这段话的 token：the counters of every run share one encoder."
	messages := []adk.AgenticMessage{schema.UserAgenticMessage(text), schema.UserAgenticMessage("再数一次")}
	shared, err := NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	wantText, err := shared.CountText(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages, err := shared.CountMessages(ctx, messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			counter, err := NewTokenCounter()
			if err != nil {
				errs <- err
				return
			}
			got, err := counter.CountText(ctx, text)
			if err != nil {
				errs <- err
				return
			}
			if got != wantText {
				errs <- fmt.Errorf("text tokens = %d, want %d", got, wantText)
			}
		})
		wg.Go(func() {
			got, err := shared.CountMessages(ctx, messages, nil)
			if err != nil {
				errs <- err
				return
			}
			if got != wantMessages {
				errs <- fmt.Errorf("message tokens = %d, want %d", got, wantMessages)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
