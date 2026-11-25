package routing

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/laravel/go-framework/broadcast"
	appscope "github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/web"
)

// Channels decides who may subscribe to an application's private and
// presence channels. A channels function registers a callback for each
// pattern:
//
//	func Channels(channel *routing.Channels) {
//		channel.Private("orders.{order}", orders.Authorize)
//		channel.Presence("teams.{team}", teams.Join)
//	}
//
// The application answers the browser's request at POST
// /broadcasting/auth, with the web middleware, when its Routes.Channels
// is set. To answer at another path, or with other middleware, route
// [Channels.Authorize] yourself.
//
// Patterns leave out the private- or presence- prefix. A {parameter}
// matches one nonempty dot-separated part of the channel's name, and the
// callback reads it with r.PathValue. Matching is case-sensitive, and the
// first pattern that matches decides, so a refusal doesn't fall through to
// a later one. A browser can't subscribe to a channel that matches no
// pattern, nor to an encrypted channel.
type Channels struct {
	routes     []channelRoute
	connection string
}

type channelRoute struct {
	kind      broadcast.Kind
	pattern   string
	parts     []string
	authorize func(r *web.Request) (*broadcast.Member, bool, error)
}

// Private authorizes subscriptions to the private channels that match
// pattern, such as orders.{order}. The callback reports whether the
// request's user may subscribe:
//
//	channel.Private("orders.{order}", func(r *web.Request) (bool, error) {
//		user := r.User[models.User]()
//		if user == nil {
//			return false, nil
//		}
//		order, err := model.Find[models.Order](r, r.PathValue("order"))
//		if err != nil {
//			return false, err
//		}
//
//		return order.UserID == user.ID, nil
//	})
//
// An error refuses the subscription as it would fail a handler, except that
// one that responds with a 404, such as a missing row, refuses it with a
// 403. Private panics for an invalid pattern, and for one registered
// twice.
func (c *Channels) Private(pattern string, authorize func(r *web.Request) (bool, error)) {
	c.add(broadcast.PrivateChannel, pattern, func(r *web.Request) (*broadcast.Member, bool, error) {
		allowed, err := authorize(r)

		return nil, allowed, err
	})
}

// Presence authorizes subscriptions to the presence channels that match
// pattern, as [Channels.Private] does. The callback returns the member that
// the channel's other subscribers see, or nil to refuse:
//
//	channel.Presence("teams.{team}", func(r *web.Request) (*broadcast.Member, error) {
//		user := r.User[models.User]()
//		if user == nil || strconv.FormatInt(user.TeamID, 10) != r.PathValue("team") {
//			return nil, nil
//		}
//
//		return &broadcast.Member{ID: strconv.FormatInt(user.ID, 10), Info: map[string]any{"name": user.Name}}, nil
//	})
func (c *Channels) Presence(pattern string, join func(r *web.Request) (*broadcast.Member, error)) {
	c.add(broadcast.PresenceChannel, pattern, func(r *web.Request) (*broadcast.Member, bool, error) {
		member, err := join(r)

		return member, member != nil, err
	})
}

// Via signs grants with the credentials of the broadcast connection named
// name, instead of the default connection's. The browser can't choose the
// connection.
func (c *Channels) Via(name string) {
	c.connection = name
}

func (c *Channels) add(kind broadcast.Kind, pattern string, authorize func(r *web.Request) (*broadcast.Member, bool, error)) {
	for _, route := range c.routes {
		if route.kind == kind && route.pattern == pattern {
			panic(fmt.Sprintf("routing: the broadcast channel %s is registered twice", pattern))
		}
	}

	parts := strings.Split(pattern, ".")
	seen := map[string]bool{}
	for _, part := range parts {
		name, isParameter := strings.CutPrefix(part, "{")
		if !isParameter {
			if broadcast.Public(part).Validate() != nil {
				panic(fmt.Sprintf("routing: the broadcast channel %s isn't a channel name with {parameters}", pattern))
			}
			continue
		}
		name, closed := strings.CutSuffix(name, "}")
		if !closed || !identifier.MatchString(name) || seen[name] {
			panic(fmt.Sprintf("routing: the broadcast channel %s has an invalid or repeated parameter %s", pattern, part))
		}
		seen[name] = true
	}

	c.routes = append(c.routes, channelRoute{kind: kind, pattern: pattern, parts: parts, authorize: authorize})
}

// Authorize answers a browser's request to subscribe to a channel, which
// sends the channel_name and socket_id fields as a form or JSON. It
// responds with the signed grant, or a 403 when the subscription is
// refused, and a 400 for a malformed request, before any callback runs.
//
// Responses aren't cached, and a request keeps the session's flash data
// for the next page.
func (c *Channels) Authorize(r *web.Request) *web.Response {
	res := c.authorize(r)
	res.Header.Set("Cache-Control", "no-store, private")

	return res
}

func (c *Channels) authorize(r *web.Request) *web.Response {
	if r.HasSession() {
		r.Session().Reflash()
	}

	socket, ok := r.Input("socket_id").(string)
	if !ok {
		return web.Abortf(http.StatusBadRequest, "Broadcast authorization requires a `socket_id` string.")
	}
	if err := broadcast.ValidateSocket(socket); err != nil {
		return web.Fail(err)
	}
	wire, ok := r.Input("channel_name").(string)
	if !ok {
		return web.Abortf(http.StatusBadRequest, "Broadcast authorization requires a `channel_name` string.")
	}

	var channel broadcast.Channel
	if name, ok := strings.CutPrefix(wire, "private-"); ok && !strings.HasPrefix(name, "encrypted-") {
		channel = broadcast.Private(name)
	} else if name, ok := strings.CutPrefix(wire, "presence-"); ok {
		channel = broadcast.Presence(name)
	} else {
		return refuse(r, slog.LevelWarn, wire, "only private and presence channels need authorization")
	}
	if channel.Validate() != nil {
		return web.Abortf(http.StatusBadRequest, "Invalid broadcast channel name.")
	}

	route, captures, ok := c.match(channel)
	if !ok {
		kind := "private"
		if channel.Kind() == broadcast.PresenceChannel {
			kind = "presence"
		}

		return refuse(r, slog.LevelWarn, wire, fmt.Sprintf("no %s channel in Routes.Channels matches it", kind))
	}
	for name, value := range captures {
		r.SetPathValue(name, value)
	}
	member, allowed, err := route.authorize(r)
	if err != nil {
		return refused(r, slog.LevelInfo, wire, fmt.Errorf("the channel's callback refused it: %w", err))
	}
	if !allowed {
		return refuse(r, slog.LevelInfo, wire, "the channel's callback refused the user")
	}

	broadcaster := broadcast.From(r)
	if c.connection != "" {
		broadcaster = broadcaster.Via(c.connection)
	}
	grant, err := broadcaster.Authorize(socket, channel, member)
	if err != nil {
		return refused(r, slog.LevelWarn, wire, err)
	}

	return web.JSON(grant)
}

// refused is the response to a callback's or a grant's error. One that
// responds with a 403 or a 404, such as a channel parameter with no row,
// or a connection that can't sign grants, refuses the subscription, and
// the log says why at level. Any other error fails the request.
func refused(r *web.Request, level slog.Level, channel string, err error) *web.Response {
	if status := web.StatusOf(err); status == http.StatusForbidden || status == http.StatusNotFound {
		return refuse(r, level, channel, err.Error())
	}

	return web.Fail(err)
}

// refuse logs why the subscription to channel was refused, and responds
// with a 403, which tells the browser nothing more.
func refuse(r *web.Request, level slog.Level, channel, reason string) *web.Response {
	appscope.Logger(r).Log(r, level, "broadcast subscription refused", "channel", channel, "reason", reason)

	return web.Abort(http.StatusForbidden)
}

// match returns the first route of the channel's kind that its name
// matches, with the parameters it captures.
func (c *Channels) match(channel broadcast.Channel) (channelRoute, map[string]string, bool) {
	values := strings.Split(channel.Name(), ".")
	for _, route := range c.routes {
		if route.kind != channel.Kind() || len(route.parts) != len(values) {
			continue
		}
		if captures, ok := route.captures(values); ok {
			return route, captures, true
		}
	}

	return channelRoute{}, nil, false
}

func (route channelRoute) captures(values []string) (map[string]string, bool) {
	captures := map[string]string{}
	for i, part := range route.parts {
		value := values[i]
		if value == "" {
			return nil, false
		}
		if name, ok := strings.CutPrefix(part, "{"); ok {
			captures[strings.TrimSuffix(name, "}")] = value
		} else if part != value {
			return nil, false
		}
	}

	return captures, true
}
