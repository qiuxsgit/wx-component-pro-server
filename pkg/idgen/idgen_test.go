package idgen_test

import (
	"context"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// fakeCounter 是内存版计数器，记录被自增的 key 以便断言命名。
type fakeCounter struct {
	values map[string]int64
	err    error
}

func newFakeCounter() *fakeCounter {
	return &fakeCounter{values: make(map[string]int64)}
}

func (f *fakeCounter) Incr(_ context.Context, key string) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.values[key]++
	return f.values[key], nil
}

func TestNextAppliesOffsetAndStep(t *testing.T) {
	cases := []struct {
		name   string
		offset int64
		step   int64
		want   []int64
	}{
		{name: "默认车道", offset: 1, step: 1, want: []int64{1, 2, 3}},
		{name: "偏移车道", offset: 2, step: 10, want: []int64{2, 12, 22}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := idgen.New(newFakeCounter(), tc.offset, tc.step)
			for i, want := range tc.want {
				got, err := g.Next(context.Background(), "authorizer")
				if err != nil {
					t.Fatalf("第 %d 次 Next() error = %v", i+1, err)
				}
				if got != want {
					t.Fatalf("第 %d 次 Next() = %d, want %d", i+1, got, want)
				}
			}
		})
	}
}

func TestNextUsesIdseqKeyNaming(t *testing.T) {
	fc := newFakeCounter()
	g := idgen.New(fc, 1, 1)

	if _, err := g.Next(context.Background(), "callback_event"); err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if _, ok := fc.values["wxcp:idseq:callback_event"]; !ok {
		t.Fatalf("计数器 key = %v, want 含 wxcp:idseq:callback_event", fc.values)
	}
}

func TestInsertPassesIDAndPropagatesError(t *testing.T) {
	g := idgen.New(newFakeCounter(), 1, 1)

	var got int64
	if err := g.Insert(context.Background(), "authorizer", func(id int64) error {
		got = id
		return nil
	}); err != nil {
		t.Fatalf("Insert() error = %v", err)
	}
	if got != 1 {
		t.Fatalf("闭包收到 id = %d, want 1", got)
	}

	wantErr := errors.New("insert failed")
	err := g.Insert(context.Background(), "authorizer", func(int64) error { return wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("Insert() error = %v, want wrap %v", err, wantErr)
	}
}

func TestNextWrapsCounterError(t *testing.T) {
	wantErr := errors.New("redis down")
	fc := newFakeCounter()
	fc.err = wantErr

	g := idgen.New(fc, 1, 1)
	_, err := g.Next(context.Background(), "authorizer")
	if !errors.Is(err, wantErr) {
		t.Fatalf("Next() error = %v, want wrap %v", err, wantErr)
	}
}
