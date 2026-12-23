package main

import (
	"bytes"
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/stdlib/host/clock"
)

type testClock struct{}

func (testClock) Sample(context.Context) (int64, int32, error) { return 86400, 0, nil }

func TestClockRouting(t *testing.T) {
	provider, err := clock.NewClockProvider(testClock{})
	if err != nil {
		t.Fatal(err)
	}
	address := testCommandGateway(t, provider)
	env := testCommandEnvironment(t, "testdata/clock")
	for _, args := range [][]string{nil, {"-rpc", address}} {
		var out bytes.Buffer
		before := time.Now().Unix() / 86400
		if err := runProgram(env, append(args, "main.mgo"), &out, &out); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out.String())
		}
		after := time.Now().Unix() / 86400
		got, err := strconv.ParseInt(out.String(), 10, 64)
		if err != nil || got < before || got > after {
			t.Fatalf("%v: got %q", args, out.String())
		}
	}
}
