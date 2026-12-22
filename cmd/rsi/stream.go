package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi"
)

// The stream experiment sends only text. It cannot run model-proposed code
// or enable tools, history chaining, external search or workspace access.
type streamInput struct {
	ID     string
	Text   string
	Mentor bool
}
type streamOutput struct {
	ID     string
	Text   string
	Stop   provider.StopReason
	Usage  provider.NormalizedUsage
	Failed bool
}

func runStreamBatch(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("stream-batch", flag.ContinueOnError)
	config := fs.String("config", "rsi.json", "RSI execution profile")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("expected named flags")
	}
	opt, err := rsi.LoadOptions(*config)
	if err != nil {
		return err
	}
	if err = resolveExecution(&opt); err != nil {
		return err
	}
	if err = opt.CheckStreamLimits(ctx); err != nil {
		return err
	}
	var batch []streamInput
	dec := json.NewDecoder(io.LimitReader(in, 8<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&batch) != nil || batch == nil || len(batch) > opt.Concurrency || dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("invalid stream batch")
	}
	env := provider.ReadEnvConfig()
	type job struct {
		client provider.Provider
		req    provider.TurnRequest
	}
	jobs := make([]job, len(batch))
	results := make([]streamOutput, len(batch))
	for i, b := range batch {
		if len(b.Text) == 0 || len(b.Text) > 40000 || len(b.ID) == 0 {
			return fmt.Errorf("invalid stream job")
		}
		spec, level, tokens := opt.Policy, opt.Thinking, opt.MaxTokens
		if b.Mentor {
			spec, level, tokens = opt.Mentor, opt.MentorThinking, opt.MentorTokens
		}
		client, e := provider.NewFromSpec(ctx, spec, env)
		if e != nil {
			return e
		}
		jobs[i] = job{client, provider.TurnRequest{
			Messages:      []provider.Message{provider.NewUserMessage(b.Text)},
			ThinkingLevel: provider.ThinkingLevel(level), MaxTokens: tokens,
		}}
	}
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seconds := rsi.DefaultTaskTimeoutSec
			if batch[i].Mentor {
				seconds = opt.MentorTimeout
			}
			c, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
			defer cancel()
			resp, e := j.client.Complete(c, j.req)
			results[i] = streamOutput{batch[i].ID, resp.Text, resp.StopReason, resp.Usage, e != nil || resp.Usage.TotalTokens() <= 0}
		}()
	}
	wg.Wait()
	return json.NewEncoder(out).Encode(struct {
		Options rsi.EvolutionOptions
		Results []streamOutput
	}{opt, results})
}
