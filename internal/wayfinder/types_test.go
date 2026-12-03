package wayfinder

import (
	"testing"

	"go.laravel.com/internal/wayfinder/source"
)

// The expected texts are PHP Wayfinder next's output for its workbench.
func TestTypesFilesMatchPHPWayfinder(t *testing.T) {
	channels := broadcastChannels([]string{"orders.{orderId}", "user.{userId}.notifications", "chat.{roomId}.messages", "public-announcements", "quirky.`tick`-$dollar.{roomId}"})
	if want := "export type BroadcastChannel = `orders.${string | number}` | `user.${string | number}.notifications` | `chat.${string | number}.messages` | `public-announcements` | `quirky.\\`tick\\`-$dollar.${string | number}`\n\n" +
		"export const BroadcastChannels = { orders: (orderId: string | number) => `orders.${orderId}` as const, user: (userId: string | number) => ({ notifications: `user.${userId}.notifications` as const }), chat: (roomId: string | number) => ({ messages: `chat.${roomId}.messages` as const }), \"public-announcements\": `public-announcements` as const, quirky: { \"`tick`-$dollar\": (roomId: string | number) => `quirky.\\`tick\\`-$dollar.${roomId}` as const } }"; channels != want {
		t.Errorf("broadcast-channels.ts =\n%s\nwant\n%s", channels, want)
	}

	events := broadcastEvents([]source.Event{
		{Name: `App\Events\OrderShipped`, See: "a", Path: "a.go", Line: 1},
		{Name: `App\Events\UserNotification`, See: "b", Path: "b.go", Line: 2},
	})
	if want := "export type BroadcastEvent = \".App\\\\Events\\\\OrderShipped\" | \".App\\\\Events\\\\UserNotification\"\n\n" +
		"export const BroadcastEvents = {\n    App: {\n        Events: {\n            /**\n             * @see a\n             * @see a.go:1\n             */\n            OrderShipped: \".App\\\\Events\\\\OrderShipped\",\n" +
		"            /**\n             * @see b\n             * @see b.go:2\n             */\n            UserNotification: \".App\\\\Events\\\\UserNotification\",\n        },\n    },\n} as const"; events != want {
		t.Errorf("broadcast-events.ts =\n%s\nwant\n%s", events, want)
	}

	if got, want := viteEnv([]EnvVariable{{Key: "APP_NAME", Value: "x"}, {Key: "VITE_APP_NAME", Value: "Laravel"}}),
		"/// <reference types=\"vite/client\" />\n\ninterface ImportMetaEnv {\n    readonly VITE_APP_NAME: string\n}\n\ninterface ImportMeta {\n    readonly env: ImportMetaEnv\n}"; got != want {
		t.Errorf("vite-env.d.ts =\n%s\nwant\n%s", got, want)
	}

	config := inertiaConfig(source.Types{Shared: "{ name: unknown, auth: { user: " + source.Ref("app/models", "User") + " | null } }"})
	if want := "import \"@inertiajs/core\";\nimport { app } from \"./types\";\n\ndeclare module '@inertiajs/core' {\n    export interface InertiaConfig {\n     sharedPageProps: { name: unknown, auth: { user: app.models.User | null } } \n    }\n}"; config != want {
		t.Errorf("inertia-config.d.ts =\n%s\nwant\n%s", config, want)
	}

	enum := enumFile(source.Decl{Name: "Priority", See: "app/enums.Priority", Path: "enums/enums.go", Line: 3,
		Enum: []source.Constant{{Name: "Low", Value: "1"}, {Name: "High", Value: "2"}}})
	if want := "export const Low = 1\nexport const High = 2\n\n/**\n * @see app/enums.Priority\n * @see enums/enums.go:3\n */\nexport const Priority = { Low, High } as const\n\nexport default Priority"; enum != want {
		t.Errorf("Priority.ts =\n%s\nwant\n%s", enum, want)
	}
}

func TestPagePath(t *testing.T) {
	for component, want := range map[string][2]string{
		"settings/profile":          {"Inertia.Pages.Settings.Profile", "Profile"},
		"auth/two-factor-challenge": {"Inertia.Pages.Auth.TwoFactorChallenge", "TwoFactorChallenge"},
		"Dashboard":                 {"Inertia.Pages.Dashboard", "Dashboard"},
	} {
		if path, name := pagePath(component); path != want[0] || name != want[1] {
			t.Errorf("pagePath(%q) = %s, %s, want %s, %s", component, path, name, want[0], want[1])
		}
	}
}
