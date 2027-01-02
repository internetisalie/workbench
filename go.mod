module github.com/internetisalie/workbench

go 1.27.3

replace (
	code.internetisalie.net/glimmer => ../glimmer
	github.com/bankai-tensei/gowaku => github.com/internetisalie/gowaku v0.3.1-0.20261225120006-954caf34ec12
	github.com/bankai-tensei/gowaku/markdown => github.com/internetisalie/gowaku/markdown v0.3.1-0.20261225120006-954caf34ec12
)

require (
	code.internetisalie.net/glimmer v0.48.0
	github.com/bankai-tensei/gowaku v0.3.0
	github.com/bankai-tensei/gowaku/markdown v0.3.0
	github.com/internetisalie/golua v0.5.0-internetisalie.8
	github.com/yuin/goldmark v1.8.8
	golang.org/x/image v0.47.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/arnodel/strftime v0.1.6 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/go-ozzo/ozzo-validation/v4 v4.7.0 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	github.com/godbus/dbus/v5 v5.2.4 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/hako/durafmt v0.0.0-20210608085754-5c1018a4e16b // indirect
	github.com/lmittmann/tint v1.2.1 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/samber/lo v1.53.0 // indirect
	github.com/samber/mo v1.17.0 // indirect
	github.com/samber/slog-common v0.22.0 // indirect
	github.com/samber/slog-multi v1.9.0 // indirect
	github.com/segmentio/fasthash v1.0.3 // indirect
	github.com/thejerf/abtime v1.0.7 // indirect
	github.com/zyedidia/generic v1.2.1 // indirect
	golang.org/x/exp v0.0.0-20260508232706-74f9aab9d74a // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)
