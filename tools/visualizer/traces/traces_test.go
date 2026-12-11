package traces

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/goforj/httpx"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"

	"github.com/pancsta/livepage"
)

func newTestView(t *testing.T, spans []StateTrace) (*View, func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	mach := am.New(ctx, am.Schema{"Ready": {}}, nil)
	view := &View{mach: mach}
	view.SetSpans(spans)

	return view, func() {
		mach.Dispose()
		cancel()
	}
}

func TestVisibleSpans(t *testing.T) {
	view, cleanup := newTestView(t, []StateTrace{
		{State: "Foo", Spans: []TraceSpan{
			{Name: "cache.miss", Desc: "query missed the cache", Start: 0, End: 10},
		}},
		{State: "Bar", Spans: []TraceSpan{
			{Name: "Bar", Start: 5, End: 15},
		}},
	})
	defer cleanup()

	if got := len(view.visibleSpans()); got != 2 {
		t.Fatalf("unfiltered spans = %d, want 2", got)
	}

	view.query = "Foo"
	spans := view.visibleSpans()
	if len(spans) != 1 || spans[0].State != "Foo" {
		t.Fatalf("state search = %+v, want Foo", spans)
	}

	view.query = "cache"
	spans = view.visibleSpans()
	if len(spans) != 1 || spans[0].State != "Foo" {
		t.Fatalf("event search = %+v, want Foo", spans)
	}
}

func TestNewPagePrefix(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mach := am.New(ctx, am.Schema{"Ready": {}}, nil)
	defer mach.Dispose()

	page, err := NewPage(ctx, mach, "/traces", false)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(page.NewHandler())
	defer srv.Close()

	res := httpx.Get[string](nil, srv.URL+"/traces/")
	if res.Err != nil {
		t.Fatalf("page: %v", res.Err)
	}
	if !strings.Contains(res.Body, `class="ruler"`) {
		t.Fatal("page response does not contain the trace ruler")
	}

	asset := httpx.Get[[]byte](nil, srv.URL+"/traces/assets/livepage.js")
	if asset.Err != nil {
		t.Fatalf("asset: %v", asset.Err)
	}
}

func TestTracePageRenders(t *testing.T) {
	view, cleanup := newTestView(t, []StateTrace{
		{State: "Foo", Spans: []TraceSpan{
			{Name: "start", Desc: "span started", Start: 0, End: 10},
		}},
		{State: "Bar", Spans: []TraceSpan{
			{Name: "Bar", Start: 5, End: 15},
		}},
	})
	view.SetSelectedState("Bar")
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	page, err := livepage.New(ctx, view, livepage.Opts{
		HtmlPage: func(body string) string {
			return strings.Replace(pageHtml, "{{body}}", body, 1)
		},
		Debounce: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(page.NewHandler())
	defer srv.Close()

	res := httpx.Get[string](nil, srv.URL)
	if res.Err != nil {
		t.Fatalf("page: %v", res.Err)
	}
	html := res.Body

	for _, want := range []string{
		"Foo",
		"Bar",
		`class="row selected"`,
		`id="st-Bar"`,
		`class="ruler"`,
		`class="timeline-range"`,
		`type="range"`,
		"data-livepage-click",
		"data-livepage-input",
		"dispatchEvent(new Event('input'",
		"Zoom in",
		"t",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered page is missing %q", want)
		}
	}
}

func TestStateFromPath(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{
			"span.name > div.state-head > div.state-body > div.state > " +
				"div#st-ErrJs.row > div.rows",
			"ErrJs",
		},
		{
			"div#st-ErrJs.row.state > div.rows",
			"ErrJs",
		},
		{
			"div.rows > div.row > div.track > input.timeline-range",
			"",
		},
	}
	for _, tt := range tests {
		if got := stateFromPath(tt.path); got != tt.want {
			t.Errorf("stateFromPath(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestTimeAtPercent(t *testing.T) {
	tests := []struct {
		min, total uint64
		pct        float64
		want       uint64
	}{
		{100, 1_000, 0, 100},
		{100, 1_000, 50, 600},
		{100, 1_000, 100, 1_100},
		{0, 0, 50, 0},
	}
	for _, tt := range tests {
		if got := timeAtPercent(tt.min, tt.total, tt.pct); got != tt.want {
			t.Errorf("timeAtPercent(%d, %d, %v) = %d, want %d",
				tt.min, tt.total, tt.pct, got, tt.want)
		}
	}
}
