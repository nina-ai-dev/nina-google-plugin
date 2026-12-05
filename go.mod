module github.com/nina-ai-dev/nina-google-plugin

go 1.26.0

require (
	github.com/gorilla/websocket v1.5.3
	github.com/nina-ai-dev/nina-live v0.4.0-rc2
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/metis-lang-dev/metis-runtime v0.0.0-20261204204310-4be0fa9e3ea5 // indirect
	github.com/metis-lang-dev/metis-worlds/libs/semantic-world/go v0.0.0-20261201164721-bae4d8ed38d1 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/sky-valley/pi v1.6.32 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.63.0 // indirect
)

// PROTOTYPE (s-5621d2ba, branch proto/keyless-setup only): nina-live's branch of the same name beside this checkout
// (setup.Paths.GeminiTasks); never for main
replace github.com/nina-ai-dev/nina-live => ../nina-live
