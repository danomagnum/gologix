package gologix_tests

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/danomagnum/gologix"
	"github.com/danomagnum/gologix/lgxtypes"
)

// TestProduce is a produced tag in each test PLC: a CONNECTION_STATUS and two DINTs.
// The PLC logic increments D0 and decrements D1, so D0 only ever goes up and D1 only ever goes down.
type testProduce struct {
	ConnectionStatus lgxtypes.CONNECTION_STATUS
	D0               int32
	D1               int32
}

// TestConsume consumes the produced tag TestProduce from each configured test PLC.
//
// It needs UDP port 2222 (and TCP 44818, since the consume runs on a gologix server) free on this machine,
// and the PLCs have to be able to reach this machine on UDP 2222.
func TestConsume(t *testing.T) {
	const tag = "TestProduce"
	const rpi = 50 * time.Millisecond

	// one server receives the produced data from every PLC: they all send to our UDP port 2222.
	srv := gologix.NewServer(gologix.NewRouter())
	go func() {
		err := srv.ListenAndServe()
		if err != nil && !errors.Is(err, gologix.ErrServerClosed) {
			t.Errorf("server stopped: %v", err)
		}
	}()
	defer srv.Close()

	tcs := getTestConfig()
	for _, tc := range tcs.TagReadWriteTests {
		t.Run(tc.PlcAddress, func(t *testing.T) {
			client := gologix.NewClient(tc.PlcAddress)
			err := client.Connect()
			if err != nil {
				t.Fatalf("couldn't connect to %s: %v", tc.PlcAddress, err)
			}
			defer func() {
				err := client.Disconnect()
				if err != nil {
					t.Errorf("problem disconnecting. %v", err)
				}
			}()

			// read it the normal way first. Everything consumed after this must be further along.
			var before testProduce
			err = client.Read(tag, &before)
			if err != nil {
				t.Fatalf("couldn't read %s: %v", tag, err)
			}
			t.Logf("read     %+v", before)
			checkStatus(t, "read", before)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			sub, err := gologix.Consume[testProduce](ctx, client, srv, tag, gologix.ConsumeOptions{RPI: rpi})
			if err != nil {
				t.Fatalf("couldn't consume %s: %v", tag, err)
			}

			// each consumed value is new data, so D0 must have gone up and D1 down since the last one.
			const want = 5
			prev := before
			start := time.Now()
			timeout := time.After(3 * time.Second)
			for got := 0; got < want; got++ {
				select {
				case v, ok := <-sub.C:
					if !ok {
						t.Fatalf("subscription ended after %d values: %v", got, sub.Err())
					}
					t.Logf("consumed %+v", v)
					checkProgress(t, "consumed value", prev, v, got > 0)
					checkStatus(t, "consumed value", v)
					prev = v
				case <-timeout:
					t.Fatalf("only got %d of %d values in 3s", got, want)
				}
			}
			t.Logf("got %d values in %v", want, time.Since(start))

			// cancelling ends the subscription and closes the connection.
			cancel()
			select {
			case <-sub.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("subscription didn't end after cancel")
			}
			for range sub.C {
			}
			if !errors.Is(sub.Err(), context.Canceled) {
				t.Errorf("Err() = %v, want context.Canceled", sub.Err())
			}

			// the client is still usable after the consume closes, and the tag has moved on from
			// the last consumed value.
			var after testProduce
			err = client.Read(tag, &after)
			if err != nil {
				t.Fatalf("couldn't read %s after consuming: %v", tag, err)
			}
			t.Logf("read     %+v", after)
			checkProgress(t, "read after consuming", prev, after, false)
		})
	}
}

// checkProgress checks that D0 went up and D1 went down from prev to cur. When strict is false they may also be
// unchanged: the first consumed value can be the same data the read before it saw, and the read after can come
// before the PLC updates again.
func checkProgress(t *testing.T, what string, prev, cur testProduce, strict bool) {
	t.Helper()
	if cur.D0 < prev.D0 || (strict && cur.D0 == prev.D0) {
		t.Errorf("%s: D0 went from %d to %d, want it increasing", what, prev.D0, cur.D0)
	}
	if cur.D1 > prev.D1 || (strict && cur.D1 == prev.D1) {
		t.Errorf("%s: D1 went from %d to %d, want it decreasing", what, prev.D1, cur.D1)
	}
}

// checkStatus checks the producing PLC reports it is running and the connection is healthy.
func checkStatus(t *testing.T, what string, v testProduce) {
	t.Helper()
	if !v.ConnectionStatus.RunMode {
		t.Errorf("%s: ConnectionStatus.RunMode is false, want true (is the PLC in run mode?)", what)
	}
	if v.ConnectionStatus.ConnectionFaulted {
		t.Errorf("%s: ConnectionStatus.ConnectionFaulted is true, want false", what)
	}
}
