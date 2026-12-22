.PHONY: all build-windows build-linux fetch-ytdlp test package clean

VERSION ?= 1.2.0

all: test build-windows build-linux package

test:
	go test -v -race ./...

build-windows:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-H=windowsgui -s -w -X hyperidm/internal/engine.AppVersion=$(VERSION)" -o dist/HyperIDM.exe ./cmd/hyperidm

build-linux:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X hyperidm/internal/engine.AppVersion=$(VERSION)" -o dist/hyperidm-linux-amd64 ./cmd/hyperidm

fetch-ytdlp:
	mkdir -p dist/cache
	@if [ ! -s dist/cache/yt-dlp.exe ]; then \
		curl -fsSL -o dist/cache/yt-dlp.exe https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe; \
	fi

package: build-windows fetch-ytdlp
	rm -f dist/HyperIDM-Extension.zip dist/HyperIDM-Windows-Portable.zip
	zip -r dist/HyperIDM-Extension.zip browser-extension
	mkdir -p dist/portable-stage/bin
	cp dist/HyperIDM.exe dist/portable-stage/
	cp dist/cache/yt-dlp.exe dist/portable-stage/bin/yt-dlp.exe
	cp scripts/Start-HyperIDM-Background.bat dist/portable-stage/
	cp scripts/README-WINDOWS.txt dist/portable-stage/
	cp -r browser-extension dist/portable-stage/
	cd dist/portable-stage && zip -r ../HyperIDM-Windows-Portable.zip .
	rm -rf dist/portable-stage

clean:
	rm -rf dist
