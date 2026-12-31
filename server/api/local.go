package api

import (
	"context"
	"fmt"

	pb "github.com/fregie/img_syncer/proto"
	"github.com/fregie/img_syncer/server/drive/local"
)

// SetDriveLocal 设置本地文件夹为存储根（桌面端主形态）。
// 文件夹选择由 Dart 侧原生 picker 完成，故无 ListDriveLocalDir。
func (a *api) SetDriveLocal(ctx context.Context, req *pb.SetDriveLocalRequest) (rsp *pb.SetDriveLocalResponse, e error) {
	rsp = &pb.SetDriveLocalResponse{Success: true}
	if req.Root == "" {
		rsp.Success, rsp.Message = false, "param error: root is empty"
		return
	}
	d, err := local.NewLocalDrive(req.Root)
	if err != nil {
		rsp.Success, rsp.Message = false, err.Error()
		return
	}
	a.im.SetDrive(d)
	// drive 指纹：规范化绝对路径，目录库缓存据此区分不同根
	a.im.SetDriveID(fmt.Sprintf("local|%s|", d.RootPath()))
	return
}
