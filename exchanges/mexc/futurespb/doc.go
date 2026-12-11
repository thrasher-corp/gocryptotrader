// Package futurespb holds the protobuf types of MEXC's futures websocket market pushes.
//
// The .proto files beside this one are MEXC's, from github.com/mexcdevelop/websocket-future-proto at commit
// 033825833318b4bc3add4481997e9f76005c6483, trimmed to the messages of the pushes GoCryptoTrader subscribes to, with
// a package and a go_package option added, their comments translated into English and formatted by buf format. The
// package keeps their generic names, such as Deal and Interval, apart from other protobuf types in the registry.
// The Go code is generated from them by make proto.
//
// The .proto sources are Apache-2.0 licensed by MEXC; see https://github.com/mexcdevelop/websocket-future-proto/blob/main/LICENSE
package futurespb
