module github.com/conao3/lean-leangage/samples/go

go 1.27

require (
	github.com/conao3/lean-leangage/langs/go v0.1.2
	github.com/conao3/leanfran-go v0.16.0
	github.com/jackc/pgx/v5 v5.13.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.4 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

replace github.com/conao3/lean-leangage/langs/go => ../../langs/go
