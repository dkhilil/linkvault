package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/chat"
	"github.com/dkhilil/linkvault/apps/server/internal/config"
	"github.com/dkhilil/linkvault/apps/server/internal/db"
)

const chatUsage = `usage: linkvault-server chat eval --make <n> --out <file.json> [--user <username|id>] [--seed <n>]
       linkvault-server chat eval --questions <file.json> [--user <username|id>] [--rerank-model <model>]

eval measures whether the chat's retrieval finds the link that answers a
question, with and without the reranking model (CHAT_RERANK_MODEL), in the
links the user can read (by default the only account's).

--make draws n passages of different links at random from --seed (the same
seed on the same data draws the same ones) and has the chat model write one
question each passage answers, in its language; --out gets them as
[{"question", "linkId", "passageId"}].

--questions runs retrieval for each question as the chat does, by fusion
order and reranked, and reports link-level hit@1, hit@3, hit@8 and MRR of
both, the reranking's latency, input tokens and estimated cost, and the
questions whose link either missed. Hand-written questions can name the
links that answer them as "expectedLinkIds": [..] instead of "linkId".
--rerank-model tries another reranking model than CHAT_RERANK_MODEL.

Run it from the server's directory with its environment (CHAT_API_KEY).`

func chatCommand(args []string) error {
	if len(args) == 0 || args[0] != "eval" {
		return errors.New(chatUsage)
	}
	flags := flag.NewFlagSet("chat eval", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), chatUsage) }
	makeN := flags.Int("make", 0, "how many questions to write")
	out := flags.String("out", "", "file for the written questions")
	seed := flags.Uint64("seed", 1, "seed of the random draw of passages")
	questionsFile := flags.String("questions", "", "questions to evaluate")
	user := flags.String("user", "", "the account whose links are searched: username or id")
	rerankModel := flags.String("rerank-model", "", "reranking model instead of CHAT_RERANK_MODEL")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	making := *makeN > 0 && *out != ""
	evaluating := *questionsFile != ""
	if making == evaluating || flags.NArg() > 0 {
		return errors.New(chatUsage)
	}
	settings := chat.LoadSettings(os.Getenv)
	if !settings.Enabled() {
		return errors.New("the evaluation needs the chat's models: set CHAT_API_KEY")
	}
	if *rerankModel != "" {
		settings.RerankModel = *rerankModel
	}
	if evaluating && !settings.Reranks() {
		return errors.New("the evaluation compares with a reranking model: set CHAT_RERANK_MODEL or --rerank-model")
	}
	var questions []chat.EvalQuestion
	if evaluating {
		data, err := os.ReadFile(*questionsFile)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &questions); err != nil {
			return fmt.Errorf("%s: %w", *questionsFile, err)
		}
		for i, q := range questions {
			if q.Question == "" || len(q.Expected()) == 0 {
				return fmt.Errorf("%s: entry %d needs a question and a linkId or expectedLinkIds", *questionsFile, i+1)
			}
		}
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	userID, err := evalUser(ctx, pool, *user)
	if err != nil {
		return err
	}
	ids, err := api.AccessibleCollectionIDs(ctx, pool, userID)
	if err != nil {
		return err
	}
	provider := &chat.Provider{Settings: settings}

	if making {
		// Created up front, so a path that can't be written fails before
		// the model is paid for the questions.
		f, err := os.Create(*out)
		if err != nil {
			return err
		}
		defer f.Close()
		made, err := chat.MakeQuestions(ctx, pool, provider, ids.Accessible, *makeN, *seed, os.Stderr)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(made, "", "  ")
		if err != nil {
			return err
		}
		if _, err := f.Write(append(data, '\n')); err != nil {
			return err
		}
		fmt.Printf("wrote %d questions to %s\n", len(made), *out)
		return f.Close()
	}

	report, err := chat.Evaluate(ctx, pool, provider, ids.Accessible, questions, os.Stderr)
	if err != nil {
		return err
	}
	report.WriteText(os.Stdout)
	return nil
}

// evalUser is the id of the account named by username or id, or of the only
// account when user is empty.
func evalUser(ctx context.Context, pool *pgxpool.Pool, user string) (int, error) {
	var id int
	if user != "" {
		if err := pool.QueryRow(ctx, `SELECT id FROM "User" WHERE username = $1 OR id::text = $1`, user).Scan(&id); err != nil {
			return 0, fmt.Errorf("no account %s: %w", strconv.Quote(user), err)
		}
		return id, nil
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(min(id), 0) FROM "User"`).Scan(&count, &id); err != nil {
		return 0, err
	}
	if count != 1 {
		return 0, fmt.Errorf("the server has %d accounts: name one with --user", count)
	}
	return id, nil
}
