module github.com/YuanZhe-99/Kyokai

go 1.27.5

tool github.com/egoist/mygo/cmd/mygo

require (
	github.com/YuanZhe-99/MyGo-Helper v0.1.0
	github.com/YuanZhe-99/MyGo-UI v0.1.1
	github.com/cloudflare/circl v1.6.5
	github.com/ebitengine/purego v0.11.3
	github.com/egoist/mygo v1.0.0-beta.14
	github.com/pkg/sftp v1.13.13
	golang.org/x/crypto v0.62.0
	golang.org/x/sys v0.51.0
)

require (
	github.com/ProtonMail/go-crypto v1.4.1 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	github.com/klauspost/compress v1.18.6 // indirect
	github.com/kr/fs v0.1.0 // indirect
	github.com/ulikunitz/xz v0.5.15 // indirect
	go.digitalxero.dev/rpm v0.3.4 // indirect
	golang.org/x/image v0.46.0 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

ignore (
	./build
	./core/target
	./core/vcpkg_installed
)
