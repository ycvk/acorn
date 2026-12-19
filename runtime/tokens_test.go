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

// The counters share one encoder; the race detector checks that counting
// only reads it.
func TestTokenCountersCountAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	text := "数一下这段话的 token：the counters of every run share one encoder."
	first, err := NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	want, err := first.CountText(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 8)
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
			if got != want {
				errs <- fmt.Errorf("tokens = %d, want %d", got, want)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
