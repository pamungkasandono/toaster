# Task runner untuk send-telemetry

default:
    @just --list

# Format seluruh file Go
fmt:
    gofmt -w .

# Pastikan tidak ada file Go yang belum terformat
fmt-check:
    @test -z "$(gofmt -l .)" || (gofmt -l . && exit 1)

# Jalankan go vet
vet:
    go vet ./...

# Jalankan seluruh unit & integration test dengan race detector
test:
    go test -v -race ./...

# Jalankan seluruh verifikasi (format, vet, test)
check: fmt-check vet test

# Build static binary produksi
build:
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o send-telemetry .

# Jalankan daemon lokal dalam mode -dry-run (tanpa token Telegram)
dry-run:
    go run . serve -socket /tmp/notify.sock -http 127.0.0.1:9911 -dry-run

# Kirim event uji ke daemon -dry-run lokal
emit-test:
    go run . emit -socket /tmp/notify.sock -source just -severity info -title "Test event" -summary "Smoke test dari justfile"

# Hapus binary dan socket lokal
clean:
    rm -f send-telemetry /tmp/notify.sock
