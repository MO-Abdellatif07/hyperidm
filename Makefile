.PHONY: all build-windows build-linux test package clean

all: test build-windows build-linux package

test:
	go test -v -race ./...

build-windows:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-H=windowsgui -s -w" -o dist/HyperIDM.exe ./cmd/hyperidm

build-linux:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o dist/hyperidm-linux-amd64 ./cmd/hyperidm

package: build-windows
	rm -f dist/HyperIDM-Extension.zip dist/HyperIDM-Windows-Portable.zip
	zip -r dist/HyperIDM-Extension.zip browser-extension
	mkdir -p dist/portable-stage
	cp dist/HyperIDM.exe dist/portable-stage/
	cp scripts/Start-HyperIDM-Background.bat dist/portable-stage/
	cp scripts/README-WINDOWS.txt dist/portable-stage/
	cp -r browser-extension dist/portable-stage/
	cd dist/portable-stage && zip -r ../HyperIDM-Windows-Portable.zip .
	rm -rf dist/portable-stage

clean:
	rm -rf dist
