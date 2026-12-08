module github.com/tryoasnafi/fastloader/benchmarks

go 1.25.0

replace github.com/tryoasnafi/fastloader => ../

require (
	github.com/graph-gophers/dataloader/v7 v7.2.0
	github.com/tryoasnafi/fastloader v0.0.0-00010101000000-000000000000
	github.com/vikstrous/dataloadgen v0.0.10
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.opentelemetry.io/otel v1.43.0 // indirect
	go.opentelemetry.io/otel/trace v1.43.0 // indirect
)
