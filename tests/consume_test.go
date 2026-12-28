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

func (v testProduce) counts() (int32, int32) { return v.D0, v.D1 }

// TestProduceNoConnSts is the same idea without a CONNECTION_STATUS, so the controller wants it named
// differently in the forward open. F0 and F1 are constants, which differ between the test PLCs.
type testProduceNoConnSts struct {
	D0 int32
	D1 int32
	F0 float32
	F1 float32
}

func (v testProduceNoConnSts) counts() (int32, int32) { return v.D0, v.D1 }

type producedCounts interface {
	counts() (d0, d1 int32)
}

// TestConsume consumes the produced tags TestProduce and TestProduceNoConnSts from each configured test PLC.
//
// It needs UDP port 2222 (and TCP 44818, since the consume runs on a gologix server) free on this machine,
// and the PLCs have to be able to reach this machine on UDP 2222.
func TestConsume(t *testing.T) {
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

			t.Run("TestProduce", func(t *testing.T) {
				testConsumeTag(t, client, srv, "TestProduce", func(t *testing.T, what string, v testProduce) {
					t.Helper()
					if !v.ConnectionStatus.RunMode {
						t.Errorf("%s: ConnectionStatus.RunMode is false, want true (is the PLC in run mode?)", what)
					}
					if v.ConnectionStatus.ConnectionFaulted {
						t.Errorf("%s: ConnectionStatus.ConnectionFaulted is true, want false", what)
					}
				})
			})
			t.Run("TestProduceNoConnSts", func(t *testing.T) {
				var first testProduceNoConnSts
				testConsumeTag(t, client, srv, "TestProduceNoConnSts", func(t *testing.T, what string, v testProduceNoConnSts) {
					t.Helper()
					// the floats never change, so every value must agree with the first read.
					if what == "read" {
						first = v
					}
					if v.F0 != first.F0 || v.F1 != first.F1 {
						t.Errorf("%s: F0, F1 = %v, %v, want %v, %v as first read", what, v.F0, v.F1, first.F0, first.F1)
					}
				})
			})
		})
	}
}

// testConsumeTag reads tag, consumes 5 values from it, cancels, and reads it again, checking each value moved
// on from the one before and passes check.
func testConsumeTag[T producedCounts](t *testing.T, client *gologix.Client, srv *gologix.Server, tag string, check func(t *testing.T, what string, v T)) {
	const rpi = 50 * time.Millisecond

	// read it the normal way first. Everything consumed after this must be further along.
	var before T
	err := client.Read(tag, &before)
	if err != nil {
		t.Fatalf("couldn't read %s: %v", tag, err)
	}
	t.Logf("read     %+v", before)
	check(t, "read", before)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sub, err := gologix.Consume[T](ctx, client, srv, tag, gologix.ConsumeOptions{RPI: rpi})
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
			check(t, "consumed value", v)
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
	var after T
	err = client.Read(tag, &after)
	if err != nil {
		t.Fatalf("couldn't read %s after consuming: %v", tag, err)
	}
	t.Logf("read     %+v", after)
	checkProgress(t, "read after consuming", prev, after, false)
	check(t, "read after consuming", after)
}

// checkProgress checks that D0 went up and D1 went down from prev to cur. When strict is false they may also be
// unchanged: the first consumed value can be the same data the read before it saw, and the read after can come
// before the PLC updates again.
func checkProgress[T producedCounts](t *testing.T, what string, prev, cur T, strict bool) {
	t.Helper()
	p0, p1 := prev.counts()
	c0, c1 := cur.counts()
	if c0 < p0 || (strict && c0 == p0) {
		t.Errorf("%s: D0 went from %d to %d, want it increasing", what, p0, c0)
	}
	if c1 > p1 || (strict && c1 == p1) {
		t.Errorf("%s: D1 went from %d to %d, want it decreasing", what, p1, c1)
	}
}

// TestConsumeKnown consumes the same tags using nothing but the controller's description of them.
func TestConsumeKnown(t *testing.T) {
	srv := gologix.NewServer(gologix.NewRouter())
	go srv.ListenAndServe()
	defer srv.Close()

	tcs := getTestConfig()
	for _, tc := range tcs.TagReadWriteTests {
		t.Run(tc.PlcAddress, func(t *testing.T) {
			client := gologix.NewClient(tc.PlcAddress)
			err := client.Connect()
			if err != nil {
				t.Fatal(err)
			}
			defer client.Disconnect()
			err = client.ListAllTags(0)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"testproduce", "testproducenoconnsts"} {
				tag := client.KnownTags[name]
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				before, err := client.ReadKnown(tag)
				if err != nil {
					t.Fatal(err)
				}
				sub, err := gologix.ConsumeKnown(ctx, client, srv, tag, gologix.ConsumeOptions{RPI: 50 * time.Millisecond})
				if err != nil {
					t.Fatal(err)
				}
				first, second := <-sub.C, <-sub.C
				cancel()
				<-sub.Done()
				t.Logf("read %v, consumed %v and %v", before, first, second)
				// the counter's name is in upper or lower case, depending on the PLC.
				d0 := func(m map[string]any) int32 {
					for _, k := range []string{"D0", "d0"} {
						if v, ok := m[k].(int32); ok {
							return v
						}
					}
					t.Fatalf("%s: no D0 in %v", tag.Name, m)
					return 0
				}
				if d0(first) < d0(before) || d0(second) <= d0(first) {
					t.Errorf("%s: D0 went from %d to %d to %d, want it increasing", tag.Name, d0(before), d0(first), d0(second))
				}
			}
		})
	}
}
