import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:provider/provider.dart';
import 'package:img_syncer/asset.dart';
import 'package:img_syncer/gallery_body.dart';
import 'package:img_syncer/state_model.dart';
import 'package:img_syncer/global.dart' as global;
import 'package:img_syncer/l10n/app_localizations.dart';
import 'package:img_syncer/proto/img_syncer.pbgrpc.dart';
import 'package:img_syncer/storage/storage.dart';
import 'package:intl/intl.dart';
import 'package:mockito/mockito.dart';
import 'package:http/http.dart' as http;

class MockImgSyncerClient extends Mock implements ImgSyncerClient {}

class MockHttpClient extends Mock implements http.Client {
  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) {
    // 404：ThumbnailFetchException 走 4xx 立即放弃分支——不重试、
    // 不碰图片解码，缩略图链路在测试环境里完全确定。
    return Future.value(
      http.StreamedResponse(Stream<List<int>>.empty(), 404),
    );
  }
}

/// 可计数的 SettingModel，追踪 addListener / removeListener 调用次数
class CountingSettingModel extends SettingModel {
  int addCount = 0;
  int removeCount = 0;

  @override
  void addListener(VoidCallback listener) {
    addCount++;
    super.addListener(listener);
  }

  @override
  void removeListener(VoidCallback listener) {
    removeCount++;
    super.removeListener(listener);
  }
}

void main() {
  group('GalleryBody listener 生命周期', () {
    late CountingSettingModel countingModel;
    late SettingModel originalModel;

    Widget buildTestWidget() {
      return MultiProvider(
        providers: [
          ChangeNotifierProvider<SettingModel>.value(value: countingModel),
          ChangeNotifierProvider(create: (_) => AssetModel()),
          ChangeNotifierProvider(create: (_) => StateModel()),
        ],
        child: MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Builder(
            builder: (context) {
              global.initI18n(context);
              return GalleryBody(useLocal: true, showAppBar: false);
            },
          ),
        ),
      );
    }

    setUp(() {
      originalModel = settingModel;
      countingModel = CountingSettingModel();
      // 替换全局 settingModel，使 GalleryBodyState 使用可计数的实例
      settingModel = countingModel;
    });

    tearDown(() {
      settingModel = originalModel;
    });

    testWidgets('挂载时注册 listener，卸载时移除', (tester) async {
      // 初始状态：尚无人调用
      expect(countingModel.addCount, 0);
      expect(countingModel.removeCount, 0);

      await tester.pumpWidget(buildTestWidget());
      await tester.pump();

      // 挂载后：addListener 应被调用 1 次
      expect(countingModel.addCount, 1);

      // 卸载 GalleryBody：pump 一个不含 GalleryBody 的新 widget
      await tester.pumpWidget(SizedBox.shrink());
      await tester.pump();

      // 卸载后：removeListener 应被调用 1 次
      expect(countingModel.removeCount, 1);
    });

    testWidgets('多次挂载/卸载不累积泄漏', (tester) async {
      for (int i = 0; i < 3; i++) {
        await tester.pumpWidget(buildTestWidget());
        await tester.pump();
        expect(countingModel.addCount, i + 1);

        await tester.pumpWidget(const SizedBox.shrink());
        await tester.pump();
        expect(countingModel.removeCount, i + 1);
      }

      // 最终 add 和 remove 次数应相等（无累积泄漏）
      expect(countingModel.addCount, 3);
      expect(countingModel.removeCount, 3);
    });
  });

  group('GalleryBody 视口窗口跟随实时滚动位置', () {
    late SettingModel originalModel;

    setUp(() {
      originalModel = settingModel;
      settingModel = CountingSettingModel();
      // checkServer 短路：不 ping 本地 gRPC，缩略图只走 mock http
      global.useRemoteServer = true;
    });

    tearDown(() {
      settingModel = originalModel;
      global.useRemoteServer = false;
    });

    // 与 contentBuilder 相同的格式（测试环境 locale = en）
    String headerFor(DateTime d) => DateFormat('EEE, MMM d', 'en').format(d);

    Asset dayAsset(int day) => Asset(
      remote: RemoteImage(
        MockImgSyncerClient(),
        '2020/01/${day.toString().padLeft(2, '0')}/a.jpg',
        date: DateTime(2020, 1, day),
        httpClient: MockHttpClient(),
      ),
    );

    testWidgets('拖动滚动条后单帧内窗口即刷新（不等 150ms 防抖）',
        (tester) async {
      final assetModel = AssetModel();
      // 30 天 × 1 张：日组高 253（日头 55 + cell 198），1 月 26 日
      // 标题位于 ~6415，jumpTo(6400) 后窗口 [5800, 7600] 覆盖它。
      assetModel.remoteAssets = List.generate(30, (i) => dayAsset(i + 1));

      await tester.pumpWidget(MultiProvider(
        providers: [
          ChangeNotifierProvider<SettingModel>.value(value: settingModel),
          ChangeNotifierProvider<AssetModel>.value(value: assetModel),
          ChangeNotifierProvider(create: (_) => StateModel()),
        ],
        child: MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Builder(
            builder: (context) {
              global.initI18n(context);
              // 日头里的 Checkbox 需要 Material 祖先（真实 app 由
              // home_page 的 Scaffold 提供）
              return Scaffold(
                body: GalleryBody(useLocal: false, showAppBar: false),
              );
            },
          ),
        ),
      ));
      await tester.pump();

      // 初始：第 1 天在窗口内，标题已构建
      expect(find.text(headerFor(DateTime(2020, 1, 1))), findsOneWidget);

      // 模拟拖动桌面版原生 Scrollbar：position 立即更新。
      // 只 pump 一帧——scrollOffset 字段的 150ms 防抖尚未触发，
      // 窗口必须读实时 position 才能画对新区域（回归点：旧实现
      // 读防抖字段，此断言会失败）。
      tester
          .state<ScrollableState>(find.byType(Scrollable).first)
          .position
          .jumpTo(6400);
      await tester.pump();

      expect(find.text(headerFor(DateTime(2020, 1, 26))), findsOneWidget);
      expect(find.text(headerFor(DateTime(2020, 1, 1))), findsNothing);

      // 推进时钟清掉缩略图合并（120ms）与防抖（150ms）定时器，
      // 避免测试结束时的 pending timer 告警。不能用 pumpAndSettle：
      // ThumbnailSkeleton 是无限循环 shimmer，永远"settle"不了。
      await tester.pump(const Duration(milliseconds: 500));
      await tester.pump(const Duration(milliseconds: 500));
    });
  });
}
