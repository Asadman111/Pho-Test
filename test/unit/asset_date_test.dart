import 'package:flutter_test/flutter_test.dart';
import 'package:img_syncer/asset.dart';
import 'package:img_syncer/storage/storage.dart';
import 'package:img_syncer/proto/img_syncer.pbgrpc.dart';
import 'package:mockito/mockito.dart';
import 'package:http/http.dart' as http;

class MockImgSyncerClient extends Mock implements ImgSyncerClient {}

class MockHttpClient extends Mock implements http.Client {}

/// dateCreated 的远端分支：目录库权威日期优先，路径正则与 now 兜底
/// 只在 date 缺失（旧数据）时生效。
void main() {
  group('Asset.dateCreated remote 权威日期', () {
    test('remote.date 存在时直接返回（不走正则、不落 now 兜底）', () {
      // 用户库真实形态：非 Pho 目录结构，旧逻辑会误判为 DateTime.now()
      final img = RemoteImage(
        MockImgSyncerClient(),
        'Sony Pictures/IMG_1234.JPG',
        httpClient: MockHttpClient(),
        date: DateTime(2019, 5, 20),
      );
      final asset = Asset(remote: img);
      expect(asset.dateCreated(), DateTime(2019, 5, 20));
    });

    test('date 缺失时回退路径正则 YYYY/MM/DD', () {
      // 注意：既有正则只认斜杠格式（YYYY/MM/DD/ 或 YYYYMMDD/）
      final img = RemoteImage(
        MockImgSyncerClient(),
        '2021/03/15/a.jpg',
        httpClient: MockHttpClient(),
      );
      final asset = Asset(remote: img);
      expect(asset.dateCreated(), DateTime(2021, 3, 15));
    });

    test('date 缺失且路径无日期时落 now 兜底（兼容旧行为）', () {
      final img = RemoteImage(
        MockImgSyncerClient(),
        'random/dir/file.jpg',
        httpClient: MockHttpClient(),
      );
      final asset = Asset(remote: img);
      final d = asset.dateCreated();
      final now = DateTime.now();
      expect(d.difference(now).abs() < const Duration(minutes: 1), isTrue);
    });
  });
}
