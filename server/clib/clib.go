package main

import "C"
import (
	"strconv"
	"strings"

	"github.com/fregie/img_syncer/server/run"
)

//export RunGrpcServer
func RunGrpcServer(cCatalogDir *C.char) (int, int) {
	// catalogDir：目录库本地缓存目录（Dart 经 MethodChannel 传入）。
	// C.GoString(nil) 返回空串，EnableCatalog("") 即不启用目录库。
	ports, err := run.RunGrpcServer(C.GoString(cCatalogDir))
	if err != nil {
		return -1, -1
	}
	re := strings.Split(ports, ",")
	if len(re) != 2 {
		return -1, -1
	}
	grpcPort, err := strconv.Atoi(re[0])
	if err != nil {
		return -1, -1
	}
	httpPort, err := strconv.Atoi(re[1])
	if err != nil {
		return -1, -1
	}
	return grpcPort, httpPort
}

func main() {}
