package viewset_test

import (
	"bytes"
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"go.laravel.com/blade"
	"go.laravel.com/internal/viewset"
	"go.laravel.com/view"
)

// views returns a view set of Blade files, by path under resources/views.
func views(t *testing.T, files map[string]string, extensions ...blade.Extension) *viewset.Set {
	t.Helper()
	set, err := newViews(files, extensions...)
	if err != nil {
		t.Fatal(err)
	}

	return set
}

func newViews(files map[string]string, extensions ...blade.Extension) (*viewset.Set, error) {
	fsys := fstest.MapFS{}
	for path, text := range files {
		fsys[path] = &fstest.MapFile{Data: []byte(text)}
	}

	return viewset.New(viewset.Options{App: fsys, Helpers: view.Funcs, Blade: blade.Registry(extensions...)})
}

var spaces = regexp.MustCompile(`\s+`)

// render renders the view and collapses its whitespace.
func render(t *testing.T, set *viewset.Set, name string, data any, fragments ...string) string {
	t.Helper()
	var html bytes.Buffer
	if err := set.Render(context.Background(), &html, name, data, fragments...); err != nil {
		t.Fatal(err)
	}

	return strings.TrimSpace(spaces.ReplaceAllString(html.String(), " "))
}

func renderErr(set *viewset.Set, name string, data any) error {
	var html bytes.Buffer

	return set.Render(context.Background(), &html, name, data)
}

type page struct {
	Title string
	Body  string
	Items []string
	User  *person
}

type person struct {
	Name string
	ID   int
}

func (p *person) Greet(greeting string) string { return greeting + ", " + p.Name }

func TestBladeRendersEchoesAndConditionals(t *testing.T) {
	set := views(t, map[string]string{
		"page.blade.html": `
<h1>{{ Title }}</h1>
<p>{{ Body }}</p>
<div>{!! Body !!}</div>
{{-- hidden --}}
@{{ literal }}
@if (User != nil)
	{{ User.Greet("Hi") }} #{{ User.ID }}
@elseif (len(Items) > 1)
	many
@else
	guest
@endif
@unless (len(Items) == 0) has items @endunless
@if (User != nil) {{ User.Name }} @endif
{{ cond(User != nil, "named", "anonymous") }}
`,
	})
	got := render(t, set, "page", page{Title: "Hello", Body: "<b>bold</b>", User: &person{Name: "Taylor", ID: 7}, Items: []string{"a"}})
	want := `<h1>Hello</h1> <p>&lt;b&gt;bold&lt;/b&gt;</p> <div><b>bold</b></div> {{ literal }} Hi, Taylor #7 has items Taylor named`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got = render(t, set, "page", page{Title: "Hello", Items: []string{"a", "b"}})
	if !strings.Contains(got, "many") || !strings.Contains(got, "anonymous") {
		t.Errorf("got %s", got)
	}
}

func TestBladeLoopsAndGoStatements(t *testing.T) {
	set := views(t, map[string]string{
		"list.blade.html": `
@for (i, item := range Items)
	@continue(item == "skip")
	{{ loop.Iteration }}/{{ loop.Count }}:{{ i }}={{ item }}@if(loop.Last)!@endif
	@for (range []string{"x"}){{ loop.Depth }}{{ loop.Parent.Index }}@endfor
@endfor
@for (_, e := range Empty) {{ e }} @empty none @endfor
@for (n := 1; n <= 3; n++){{ n }}@endfor
@for (n := 6; n > 0; n -= 2){{ n }}@endfor
@for (i := range 2)[{{ i }}]@endfor
@switch(Items[0])
	@case("z", "a")
	@case("b")
		first-a
		@break
	@default
		other
@endswitch
@go(total := 1)
@go
	total += 2
	total++
	label := printf("total: %d", total)
	a, b := 1, 2
	a, b = b, a
@endgo
{{ label }} {{ a }}{{ b }}
@go(count := 0)@for (range Items)@go(count++)@endfor{{ count }}
@for (_, n := range []int{1, 2, 3})@switch(n)@case(2)@break(true)@default[{{ n }}]@endswitch @endfor
@for (i, r := range "héy")[{{ i }}:{{ string(r) }}:{{ r }}]@endfor
`,
	})
	got := render(t, set, "list", map[string]any{"Items": []string{"a", "skip", "c"}, "Empty": []string{}})
	want := `1/3:0=a 20 3/3:2=c! 22 none 123642[0][1] first-a total: 4 21 3 [1] [0:h:104][1:é:233][3:y:121]`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeExpressionsFollowGo(t *testing.T) {
	set := views(t, map[string]string{
		"page.blade.html": `{{ 7 / 2 }} {{ 7.0 / 2 }} {{ Done }} {{ "a" + "b" }} {{ len("héllo") }} {{ Count == 2 }} ` +
			`{{ Items[1:] }} {{ int(2.9) }} {{ string(Status) }} {{ or(Empty, "fallback") }}`,
		"bad.blade.html": `{{ Count == "2" }}`,
	})
	type status string
	data := map[string]any{"Done": true, "Count": int8(2), "Items": []int{1, 2, 3}, "Status": status("paid"), "Empty": ""}
	if got, want := render(t, set, "page", data), `3 3.5 true ab 6 true [2 3] 2 paid fallback`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if err := renderErr(set, "bad", data); err == nil || !strings.Contains(err.Error(), "mismatched types int8 and string") {
		t.Errorf("mismatched types: %v", err)
	}
}

func TestBladeLayoutsAndIncludes(t *testing.T) {
	set := views(t, map[string]string{
		"layouts/app.blade.html": `<title>@yield("title", "Default")</title>
@section("nav")<nav>main</nav>@show
@hasSection("aside")<aside>@yield("aside")</aside>@endif
<main>@yield("content")</main>
@stack("scripts")`,
		"page.blade.html": `@extends("layouts.app")
@section("title", Title)
@section("nav")@parent<nav>page</nav>@endsection
@section("content")
	@for (_, item := range Items)
		@include("partials.row", M{"extra": "!"})
	@endfor
	@includeIf("missing")
	@includeWhen(Title, "partials.row", M{"item": "when", "extra": ""})
	@includeFirst([]string{"missing", "partials.row"}, M{"item": "first"})
	@each("partials.row", []string{"e1"}, "item")
	@push("scripts")<script>{{ Title }}</script>@endpush
	@prepend("scripts")<script>first</script>@endprepend
	@once<i>once</i>@endonce
@endsection`,
		"partials/row.blade.html": `<li>{{ Item }}{{ Extra }}</li>@once<i>row</i>@endonce`,
	})
	got := render(t, set, "page", page{Title: "Home", Items: []string{"a", "b"}})
	// html/template writes the title as a JavaScript string inside <script>.
	want := `<title>Home</title> <nav>main</nav><nav>page</nav><main> <li>a!</li><i>row</i> <li>b!</li> <li>when</li> <li>first</li> <li>e1</li> <i>once</i></main> <script>first</script><script>"Home"</script>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeFragments(t *testing.T) {
	set := views(t, map[string]string{
		"posts.blade.html": `<div>@fragment("form")<form>{{ Title }}</form>@endfragment</div>`,
	})
	if got := render(t, set, "posts", page{Title: "x"}); got != `<div><form>x</form></div>` {
		t.Errorf("full page: got %s", got)
	}
	if got := render(t, set, "posts", page{Title: "x"}, "form"); got != `<form>x</form>` {
		t.Errorf("fragment: got %s", got)
	}
}

func TestBladeHelpers(t *testing.T) {
	set := views(t, map[string]string{
		"helpers.blade.html": `<div @class(M{"p-4": true, "active": Active, "hidden": !Active}) @style(M{"color: red": true, "font-weight: bold": Active})></div>
<input @checked(Active) @disabled(false)>
<script>var data = @json(Data);</script>
<a href="{{ URL }}">{{ printf("%.2f", 1234.5) }}</a>`,
	})
	got := render(t, set, "helpers", map[string]any{"Active": true, "Data": map[string]any{"a": 1}, "URL": "javascript:alert(1)"})
	want := `<div class="p-4 active" style="color: red; font-weight: bold;"></div> <input checked > <script>var data = {"a":1};</script> <a href="#ZgotmplZ">1234.50</a>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeErrorsNameTheBladeLine(t *testing.T) {
	_, err := newViews(map[string]string{"broken.blade.html": "<p>\n@if(A)\n"})
	if err == nil || !strings.Contains(err.Error(), "resources/views/broken.blade.html:2: @if is never closed") {
		t.Errorf("compile error: %v", err)
	}

	_, err = newViews(map[string]string{"greeting.html": "", "greeting.blade.html": ""})
	if err == nil || !strings.Contains(err.Error(), "are both named greeting") {
		t.Errorf("name clash: %v", err)
	}

	set := views(t, map[string]string{"page.blade.html": "<p>\n\n{{ Titel }}</p>"})
	err = renderErr(set, "page", page{})
	if err == nil || !strings.Contains(err.Error(), "resources/views/page.blade.html:3:") || !strings.Contains(err.Error(), "Titel") {
		t.Errorf("render error: %v", err)
	}
}

func TestBladeAnonymousComponents(t *testing.T) {
	set := views(t, map[string]string{
		"components/alert.blade.html": `@props(M{"type": "info", "message": nil})
<div {{ Attributes.Merge(M{"class": "alert alert-" + Type}) }}>
	@if (Title != nil)<h4 {{ Title.Attributes }}>{{ Title }}</h4>@endif
	{{ Message }}
	@if (Slot)<p>{{ Slot }}</p>@endif
</div>`,
		"components/card/index.blade.html": `<section>{{ Slot }}</section>`,
		"components/menu.blade.html":       `@props(M{"color": "gray"})<ul>{{ Slot }}</ul>`,
		"components/menu/item.blade.html":  `@aware(M{"color": "gray"})<li class="{{ Color }}">{{ Slot }}</li>`,
		"page.blade.html": `
<x-alert type="error" :message="Title" class="mb-4" data-id="{{ User.ID }}">
	<x-slot:title class="bold">Oops</x-slot>
	@for (_, item := range Items)<b>{{ item }}</b>@endfor
</x-alert>
<x-alert message="plain" />
<x-card>{{ Title }}</x-card>
<x-menu color="purple"><x-menu.item>One</x-menu.item></x-menu>
<x-dynamic-component :component="` + "`card`" + `">dyn</x-dynamic-component>
@for (_, item := range Items)<x-card>{{ loop.Index }}:{{ item }}</x-card>@endfor
`,
	})
	got := render(t, set, "page", page{Title: "Failed", Items: []string{"a", "b"}, User: &person{ID: 3}})
	want := `<div class="alert alert-error mb-4" data-id="3"> <h4 class="bold">Oops</h4> Failed <p><b>a</b><b>b</b></p></div> ` +
		`<div class="alert alert-info"> plain </div> ` +
		`<section>Failed</section> <ul><li class="purple">One</li></ul> <section>dyn</section> <section>0:a</section><section>1:b</section>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	_, err := newViews(map[string]string{"page.blade.html": "\n<x-nope />"})
	if err == nil || !strings.Contains(err.Error(), "page.blade.html:2: <x-nope>: there's no component named nope") {
		t.Errorf("unknown component: %v", err)
	}
}

type Alert struct {
	view.Component
	Type    string `prop:"type,required"`
	Count   int
	Title   view.Slot
	mounted string
}

func (a *Alert) Mount(ctx context.Context) error {
	a.mounted = "mounted"
	return nil
}

func (a *Alert) IsError() bool { return a.Type == "error" }

func (a *Alert) Mounted() string { return a.mounted }

func (a *Alert) ShouldRender(ctx context.Context) bool { return a.Type != "hidden" }

type Badge struct {
	view.Component
	Label string
}

func (Badge) Template() string { return `<span {{ Attributes }}>{{ Label }}</span>` }

func TestBladeClassComponents(t *testing.T) {
	set := views(t, map[string]string{
		"components/alert.blade.html": `<div {{ Attributes.Class(M{"alert": true, "error": IsError()}) }}>{{ Title }}|{{ Type }}|{{ Count + 1 }}|{{ Mounted() }}|{{ Slot }}</div>`,
		"page.blade.html": `<x-alert type="error" count="2" id="a"><x-slot:title>T</x-slot>body</x-alert>
@go(count := N)
<x-alert type="info" :count />
<x-alert type="hidden" />
<x-badge label="new" class="b" />`,
	}, blade.Component[Alert]("alert"), blade.Component[Badge]("badge"))
	got := render(t, set, "page", map[string]any{"N": 5})
	want := `<div class="alert error" id="a">T|error|3|mounted|body</div> <div class="alert">|info|6|mounted|</div> <span class="b">new</span>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	_, err := newViews(map[string]string{
		"components/alert.blade.html": ``,
		"page.blade.html":             `<x-alert count="1" />`,
	}, blade.Component[Alert]("alert"))
	if err == nil || !strings.Contains(err.Error(), "<x-alert> needs the type attribute") {
		t.Errorf("missing required prop: %v", err)
	}

	set = views(t, map[string]string{
		"components/alert.blade.html": ``,
		"page.blade.html":             `<x-alert type="x" count="many" />`,
	}, blade.Component[Alert]("alert"))
	if err := renderErr(set, "page", nil); err == nil || !strings.Contains(err.Error(), "the count attribute") {
		t.Errorf("bad prop: %v", err)
	}
}

type money struct{ cents int64 }

type metrics struct{ revenue int }

func (m *metrics) MonthlyRevenue(ctx context.Context) int { return m.revenue }

func TestBladeExtensions(t *testing.T) {
	extensions := []blade.Extension{
		blade.Directive("money", func(args *blade.Args) (string, error) {
			return "{{printf \"$%.2f\" " + args.Expr(0) + "}}", args.Err()
		}),
		blade.Directive("shout", func(args *blade.Args) (string, error) {
			return "{{upper " + args.Expr(0) + "}}!", args.Err()
		}),
		blade.If("disk", func(ctx context.Context, name string) bool { return name == "local" }),
		blade.Stringable(func(m money) string { return "€" + strings.Repeat("9", int(m.cents)) }),
		blade.Expose("OrderStatus", map[string]any{"Shipped": "shipped"}),
		blade.Expose("Format", map[string]any{"Upper": strings.ToUpper}),
		blade.Inject("metrics", func(ctx context.Context) any { return &metrics{revenue: 42} }),
		blade.Precompile(func(source string) string { return strings.ReplaceAll(source, "@@today", "TODAY") }),
	}
	set := views(t, map[string]string{
		"page.blade.html": `@money(Price) @shout("hi")
@disk("s3") on s3 @elsedisk("local") local @enddisk
@unlessdisk("s3") not s3 @enddisk
{{ Total }}
@if (Status == OrderStatus.Shipped) shipped @endif
{{ Format.Upper("x") }}
@inject("metrics", "metrics")
{{ metrics.MonthlyRevenue() }}
@@today`,
	}, extensions...)
	got := render(t, set, "page", map[string]any{"Price": 3.5, "Total": money{cents: 2}, "Status": "shipped"})
	want := `$3.50 HI! local not s3 €99 shipped X 42 TODAY`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	_, err := newViews(map[string]string{"page.blade.html": `{{ OrderStatus.Pending }}`}, extensions...)
	if err == nil || !strings.Contains(err.Error(), "OrderStatus has no member Pending") {
		t.Errorf("missing member: %v", err)
	}
}

func TestBladeTextViewsDontEscape(t *testing.T) {
	set := views(t, map[string]string{"mail/welcome.blade.txt": "Hi {{ Name }},\n@if (Admin)You're an admin.@endif\n"})
	var text bytes.Buffer
	if err := set.RenderText(context.Background(), &text, "mail.welcome", map[string]any{"Name": "<Taylor>", "Admin": true}); err != nil {
		t.Fatal(err)
	}
	if got, want := text.String(), "Hi <Taylor>,\nYou're an admin."; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

func TestBladeAttributesKeepContextualEscaping(t *testing.T) {
	set := views(t, map[string]string{
		"components/link.blade.html": `<a {{ Attributes }}>go</a>`,
		"page.blade.html":            `<x-link :href="Body" :onclick="Title" /><x-link href="javascript:void(0)" onclick="save()" />`,
	})
	got := render(t, set, "page", page{Title: "alert(1)", Body: "javascript:alert(1)"})
	want := `<a href="#ZgotmplZ" onclick="&#34;alert(1)&#34;">go</a><a href="javascript:void(0)" onclick="save()">go</a>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeAttributesHoldGoStrings(t *testing.T) {
	set := views(t, map[string]string{
		"components/tag.blade.html": `<b {{ Attributes }}>{{ Slot }}</b>`,
		"page.blade.html":           `<x-tag :title="cond(Title == "", "none", Title)" class="tag {{ cond(Body != "", "full", "empty") }}">x</x-tag>`,
	})
	if got, want := render(t, set, "page", page{Title: "T"}), `<b title="T" class="tag empty">x</b>`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeStacksReachLayoutsRenderedByName(t *testing.T) {
	set := views(t, map[string]string{
		"layout.blade.html": `<head>@stack("css")</head><script>@stack("js")</script>@yield("body")`,
		"child.blade.html":  `@extends("layout")@push("css")<style></style>@endpush @push("js")go()@endpush @section("body")ok @endsection`,
		"page.blade.html":   `@include(Title)`,
	})
	if got, want := render(t, set, "page", page{Title: "child"}), `<head><style></style></head><script>go()</script>ok`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeDynamicComponentsFindViewsLikeTags(t *testing.T) {
	set := views(t, map[string]string{
		"components/card/card.blade.html": `<section>{{ Slot }}</section>`,
		"components/menu.blade.html":      `@props(M{"color": "gray"})<ul>{{ Slot }}</ul>`,
		"components/wrapper.blade.html":   `<div>{{ Slot }}</div>`,
		"components/menu/item.blade.html": `@aware(M{"color": "gray"})<li class="{{ Color }}">{{ Slot }}</li>`,
		"page.blade.html": `<x-dynamic-component component="card">a</x-dynamic-component>` +
			`<x-dynamic-component :component='"card"'>b</x-dynamic-component>` +
			`<x-menu color="red"><x-wrapper><x-menu.item>c</x-menu.item></x-wrapper></x-menu>`,
	})
	want := `<section>a</section><section>b</section><ul><div><li class="red">c</li></div></ul>`
	if got := render(t, set, "page", page{}); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeConditionsUseZeroValues(t *testing.T) {
	set := views(t, map[string]string{
		"page.blade.html": `@if (Empty)if @endif @unless (Empty)unless @endunless {{ cond(!Empty, "not", "") }} ` +
			`{{ cond(Empty || None, "or", "neither") }} @if (Zero)zero-string @endif @if (When)when @endif {{ or(M{}, None, "fallback") }} ` +
			`@if (or(None, Empty))or-if @endif {{ len([]M{{"a": 1}}) }} {{ M{"a": M{"b": "}}"}}["a"]["b"] }} <i @class(M{"count": Count, "items": Items, "on": On})></i>`,
	})
	data := map[string]any{"Empty": "", "Zero": "0", "None": []string{}, "Count": int64(0), "Items": []string{}, "On": int64(2), "When": time.Time{}}
	if got, want := render(t, set, "page", data), `unless not neither zero-string fallback 1 }} <i class="on"></i>`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBladeInjectionsReachSections(t *testing.T) {
	set := views(t, map[string]string{
		"layout.blade.html": `@yield("body")`,
		"page.blade.html":   "@extends(\"layout\")\n@inject(\"site\", \"site\")\n@section(\"body\"){{ site }}@endsection",
	}, blade.Inject("site", func(context.Context) any { return "Laravel" }))
	if got := render(t, set, "page", nil); got != "Laravel" {
		t.Errorf("got %q", got)
	}
}

func TestBladeRendersConcurrently(t *testing.T) {
	set := views(t, map[string]string{
		"layout.blade.html": `@stack("s")|@yield("body")`,
		"page.blade.html":   `@extends("layout")@section("body"){{ Title }}@endsection @push("s"){{ Title }}@endpush @once!@endonce`,
	})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			title := strconv.Itoa(i)
			if got, want := render(t, set, "page", page{Title: title}), "!"+title+"|"+title; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
	wg.Wait()
}

func TestBladeReloadParsesChangedViews(t *testing.T) {
	fsys := fstest.MapFS{
		"page.blade.html": {Data: []byte(`@includeIf("extra")[@include("part")]`)},
		"part.blade.html": {Data: []byte(`one`)},
	}
	set, err := viewset.New(viewset.Options{App: fsys, Reload: true, Helpers: view.Funcs, Blade: blade.Registry()})
	if err != nil {
		t.Fatal(err)
	}
	if got := render(t, set, "page", nil); got != "[one]" {
		t.Errorf("got %q", got)
	}

	fsys["part.blade.html"] = &fstest.MapFile{Data: []byte(`two`), ModTime: time.Now()}
	if got := render(t, set, "page", nil); got != "[two]" {
		t.Errorf("after an edit, got %q", got)
	}

	// A new view can change how other views compile, so every view parses again.
	fsys["extra.blade.html"] = &fstest.MapFile{Data: []byte(`extra`)}
	if got := render(t, set, "page", nil); got != "extra[two]" {
		t.Errorf("after a new view, got %q", got)
	}
}

func TestBladeCapturesNestedSlotsAndPushes(t *testing.T) {
	set := views(t, map[string]string{
		"components/box.blade.html":  `@props(M{"tone": "quiet"})<div>{{ Title }}|{{ Slot }}</div>`,
		"components/item.blade.html": `@aware(M{"tone": "plain"})<i class="{{ Tone }}">{{ Slot }}</i>`,
		"page.blade.html": `<p>before</p>@for (_, item := range Items)<x-box tone="loud"><x-slot:title><b>{{ item }}</b></x-slot>` +
			`<x-item>{{ item }}</x-item>@pushOnce("js")<script>once</script>@endPushOnce @pushIf(item == "b", "js")<script>{{ item }}</script>@endPushIf</x-box>@endfor` +
			`<p>after</p>@stack("js")`,
	})
	got := render(t, set, "page", page{Items: []string{"a", "b"}})
	want := `<p>before</p><div><b>a</b>|<i class="loud">a</i></div><div><b>b</b>|<i class="loud">b</i></div><p>after</p><script>once</script><script>"b"</script>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
