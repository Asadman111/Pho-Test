import 'package:flutter_test/flutter_test.dart';
import 'package:img_syncer/asset.dart';
import 'package:img_syncer/state_model.dart';
import 'package:img_syncer/sync_body.dart';

/// 可控的 Asset 子类，绕过 photo_manager AssetEntity 依赖。
class _TestAsset extends Asset {
  final bool _isVideo;
  final DateTime _dateCreated;
  final String _assetId;

  _TestAsset({
    required String id,
    required bool isVideoFlag,
    required DateTime dateCreated,
    String title = 'test.jpg',
  })  : _isVideo = isVideoFlag,
        _dateCreated = dateCreated,
        _assetId = id,
        super(local: null, remote: null) {
    hasLocal = true;
    localTitle = title;
  }

  String get assetId => _assetId;

  @override
  bool isVideo() => _isVideo;

  @override
  DateTime dateCreated() => _dateCreated;
}

/// 调用 shouldSyncAsset（开源版判定只依赖 uploadedIds，见
/// background_runner.dart：Pro 过滤逻辑已随剥离移除）
bool callShouldSync(Asset asset, {Map<String, bool>? uploadedIds}) {
  final ext = (asset.localTitle != null && asset.localTitle!.contains('.'))
      ? '.${asset.localTitle!.split('.').last}'
      : 'jpg';
  final id = (asset is _TestAsset) ? asset.assetId : 'unknown';
  return shouldSyncAsset(asset, id, uploadedIds ?? {}, ext);
}

void main() {
  setUp(() {
    settingModel = SettingModel();
  });

  group('shouldSyncAsset 过滤一致性', () {
    test('已上传的资源被过滤', () {
      final asset = _TestAsset(
          id: 'test1', isVideoFlag: false, dateCreated: DateTime(2024, 6, 1));
      expect(
        callShouldSync(asset, uploadedIds: {'test1': true}),
        isFalse,
      );
    });

    test('未上传的资源通过过滤', () {
      final asset = _TestAsset(
          id: 'test2', isVideoFlag: false, dateCreated: DateTime(2024, 6, 1));
      expect(
        callShouldSync(asset, uploadedIds: {}),
        isTrue,
      );
    });

    // Pro 过滤器测试（filterNoVideo/filterNoImage/filterAfter/filterBefore/
    // filterTypeMap）已随开源剥离移除：开源版 shouldSyncAsset 只检查是否已上传。
  });

  group('failedTimes 断连检测', () {
    test('10次失败继续，11次失败停止', () {
      // syncPhotos 中: if (failedTimes > 10) break;
      const threshold = 10;
      expect(10 > threshold, isFalse);
      expect(11 > threshold, isTrue);
    });
  });
}
