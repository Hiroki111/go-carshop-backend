package replay_test

import (
	"context"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/replay"
	"github.com/stretchr/testify/require"
)

func TestRun_RepublishesEveryDeadLetterWithItsKeyAndValueInOrder(t *testing.T) {
	src, dst, _ := setup("a", "b", "c")

	n, err := replay.Run(context.Background(), src, dst)

	require.NoError(t, err)
	require.Equal(t, 3, n, "the number of records republished")
	require.Equal(t, []sentMessage{
		{Key: "key-a", Value: "a"},
		{Key: "key-b", Value: "b"},
		{Key: "key-c", Value: "c"},
	}, dst.sent)
}

// A record counts as done only when Kafka has it on the orders topic. If the
// program stopped between the two steps, the record would be republished again,
// which is harmless (message-service skips a duplicate), and not lost.
func TestRun_CommitsADeadLetterOnlyAfterItWasRepublished(t *testing.T) {
	src, dst, j := setup("a", "b")

	_, err := replay.Run(context.Background(), src, dst)

	require.NoError(t, err)
	require.Equal(t, []string{"publish a", "commit a", "publish b", "commit b"}, j.Entries())
}

// The record that couldn't be republished, and every record after it, stay
// where they are, so that the next run starts with them.
func TestRun_AFailedRepublishStopsTheRunAndLeavesTheRecordUncommitted(t *testing.T) {
	src, dst, j := setup("a", "b", "c")
	dst.failOn, dst.err = "b", errBroker

	n, err := replay.Run(context.Background(), src, dst)

	require.ErrorIs(t, err, errBroker)
	require.Equal(t, 1, n)
	require.Equal(t, []string{"publish a", "commit a", "publish b (failed)"}, j.Entries())
}

func TestRun_AnEmptyDeadLetterTopicFinishesAtOnce(t *testing.T) {
	src, dst, j := setup()

	n, err := replay.Run(context.Background(), src, dst)

	require.NoError(t, err)
	require.Equal(t, 0, n)
	require.Empty(t, j.Entries())
}

// Ctrl+C while a record is being republished: the record isn't known to be on
// the orders topic, so it isn't committed.
func TestRun_CancellingStopsWithoutCommittingTheRecordInProgress(t *testing.T) {
	src, dst, j := setup("a", "b", "c")
	dst.blockOn = "b"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := replay.Run(ctx, src, dst)
		done <- result{n: n, err: err}
	}()
	require.Eventually(t, func() bool {
		return len(j.Entries()) == 3
	}, 5*time.Second, 10*time.Millisecond, "replay should be waiting to publish b by now")

	cancel()

	got := <-done
	require.ErrorIs(t, got.err, context.Canceled)
	require.Equal(t, 1, got.n)
	require.Equal(t, []string{"publish a", "commit a", "publish b (waiting)", "publish b (cancelled)"}, j.Entries())
}

// Three cases that were not on the list we agreed on. They decide what happens when
// something other than the publish goes wrong: in all of them, the run stops, and
// reports why, instead of carrying on with a broker that may be gone.
//
// The number Run returns is how many records were republished before it stopped.

func TestRun_AFailedFirstPollRepublishesNothing(t *testing.T) {
	src, dst, j := setup()
	src.pollErr = errBroker

	n, err := replay.Run(context.Background(), src, dst)

	require.ErrorIs(t, err, errBroker)
	require.Equal(t, 0, n)
	require.Empty(t, j.Entries())
}

func TestRun_AFailedLaterPollStopsTheRunAfterTheRecordsBeforeIt(t *testing.T) {
	src, dst, j := setup("a")
	src.pollErr = errBroker // returned once "a" has been handed out

	n, err := replay.Run(context.Background(), src, dst)

	require.ErrorIs(t, err, errBroker)
	require.Equal(t, 1, n, "a was republished before the poll failed")
	require.Equal(t, []string{"publish a", "commit a"}, j.Entries())
}

func TestRun_AFailedCommitStopsTheRun(t *testing.T) {
	src, dst, j := setup("a", "b")
	src.commitErr = errBroker

	n, err := replay.Run(context.Background(), src, dst)

	require.ErrorIs(t, err, errBroker)
	require.Equal(t, 1, n, "a record that was republished counts, even if committing it failed")
	require.Equal(t, []string{"publish a", "commit a (failed)"}, j.Entries())
}
