package routes

import (
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func Channels(channel *routing.Channels) {
	channel.Private("orders.{order}", func(*web.Request) (bool, error) { return true, nil })
	channel.Private("user.{id}.notifications", func(*web.Request) (bool, error) { return true, nil })
}
