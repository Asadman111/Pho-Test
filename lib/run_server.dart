import 'dart:io';

import 'package:flutter/services.dart';
import 'package:path_provider/path_provider.dart';

/// 启动嵌入式 Go gRPC/HTTP 服务，返回 "grpcPort,httpPort"。
/// catalogDir 作为参数传给 Go 侧（EnableCatalog），用于目录库的本地缓存。
Future<String> runServer() async {
  final support = await getApplicationSupportDirectory();
  final catalogDir = Directory(
    '${support.path}${Platform.pathSeparator}pho-catalog',
  );
  await catalogDir.create(recursive: true);
  return await const MethodChannel('com.example.img_syncer/RunGrpcServer')
      .invokeMethod('RunGrpcServer', catalogDir.path);
}
