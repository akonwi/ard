module example.com/ard-cli-poc

go 1.27.0

require (
	github.com/akonwi/ard/compiler v0.50.0
	golang.org/x/term v0.10.0
)

require (
	github.com/pelletier/go-toml/v2 v2.2.4 // indirect
	golang.org/x/mod v0.41.0 // indirect
	golang.org/x/sync v0.23.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/text v0.33.0 // indirect
	golang.org/x/tools v0.51.0 // indirect
)

replace github.com/akonwi/ard/compiler => ../../compiler
