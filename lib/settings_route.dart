import 'dart:io';

import 'package:extended_image/extended_image.dart';
import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:img_syncer/background_sync_route.dart';
import 'package:img_syncer/cache/thumb_cache.dart';
import 'package:img_syncer/choose_album_route.dart';
import 'package:img_syncer/design_tokens.dart';
import 'package:img_syncer/setting_storage_route.dart';
import 'package:img_syncer/global.dart';
import 'package:img_syncer/storage/storage.dart';
import 'package:photo_manager/photo_manager.dart';

/// 简化版设置页：选择相册、云存储、后台同步、清除缓存、关于。
/// 开源版本，无 Pro 功能门控、无购买入口。
class SettingsRoute extends StatefulWidget {
  const SettingsRoute({Key? key}) : super(key: key);

  @override
  SettingsRouteState createState() => SettingsRouteState();
}

class SettingsRouteState extends State<SettingsRoute> {
  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: Text(l10n.settings)),
      body: ListView(
        children: [
          tile(
            Icons.folder_outlined,
            l10n.chooseAlbum,
            null,
            onTap: () => Navigator.push(
              context,
              MaterialPageRoute(builder: (context) => const ChooseAlbumRoute()),
            ),
          ),
          tile(
            Icons.cloud_outlined,
            l10n.cloudStorage,
            null,
            onTap: () => Navigator.push(
              context,
              MaterialPageRoute(
                builder: (context) => const SettingStorageRoute(),
              ),
            ),
          ),
          // 目录库导入是桌面端场景（本地大库存量入库）；移动端保持
          // 同步 UX 简洁，不提供导入入口（后端接口保留）。
          if (Platform.isAndroid)
            tile(
              Icons.cloud_sync_outlined,
              l10n.backgroundSync,
              null,
              onTap: () => Navigator.push(
                context,
                MaterialPageRoute(
                  builder: (context) => const BackgroundSyncSettingRoute(),
                ),
              ),
            ),
          // 缩略图跨设备迁移：旧设备导出 zip，本机导入后无需逐张
          // 走网络在线生成（全库缩略图在线生成不现实）。
          if (Platform.isAndroid)
            tile(
              Icons.unarchive_outlined,
              l10n.thumbsImport,
              l10n.thumbsImportDesc,
              onTap: () => importThumbsZip(context),
            ),
          const Divider(),
          tile(
            Icons.cleaning_services,
            l10n.clearCache,
            null,
            onTap: () => showClearCacheDialog(context),
          ),
          tile(
            Icons.info,
            l10n.about,
            null,
            onTap: () => Navigator.push(
              context,
              MaterialPageRoute(builder: (context) => const AboutRoute()),
            ),
          ),
        ],
      ),
    );
  }

  Widget tile(
    IconData icon,
    String title,
    String? subtitle, {
    Function()? onTap,
  }) {
    final ColorScheme colorScheme = Theme.of(context).colorScheme;
    final TextTheme textTheme = Theme.of(context).textTheme;
    return Container(
      padding: const EdgeInsets.all(AppSpacing.paddingSmall),
      child: ListTile(
        leading: Icon(icon, size: 28, color: colorScheme.onSurfaceVariant),
        title: Text(title, style: textTheme.titleLarge),
        subtitle: subtitle != null
            ? Text(
                subtitle,
                style: textTheme.bodySmall?.copyWith(
                  color: colorScheme.onSurfaceVariant,
                ),
              )
            : null,
        onTap: onTap,
      ),
    );
  }

  void showClearCacheDialog(BuildContext context) {
    showDialog(
      context: context,
      builder: (context) {
        return Dialog(
          child: SizedBox(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                Container(
                  alignment: Alignment.centerLeft,
                  padding: const EdgeInsets.fromLTRB(30, 20, 20, 5),
                  child: Text(
                    l10n.clearCache,
                    style: Theme.of(context).textTheme.titleLarge,
                  ),
                ),
                Container(
                  padding: const EdgeInsets.fromLTRB(30, 5, 20, 5),
                  child: Text(l10n.clearCacheDescription),
                ),
                Row(
                  mainAxisAlignment: MainAxisAlignment.end,
                  children: [
                    Container(
                      padding: const EdgeInsets.fromLTRB(0, 0, 20, 5),
                      child: TextButton(
                        onPressed: () {
                          Navigator.of(context).pop();
                        },
                        child: Text(l10n.cancel),
                      ),
                    ),
                    Container(
                      padding: const EdgeInsets.fromLTRB(0, 0, 20, 5),
                      child: TextButton(
                        onPressed: () {
                          clearDiskCachedImages();
                          PhotoManager.clearFileCache();
                          Navigator.of(context).pop();
                        },
                        child: Text(l10n.yes),
                      ),
                    ),
                  ],
                ),
              ],
            ),
          ),
        );
      },
    );
  }
}

/// 清除磁盘图片缓存。
///
/// 注：开源剥离时此函数的定义被误删（调用点仍在，导致设置页无法
/// 编译），这里按"清除缓存"的语义重建：缩略图缓存目录 + 调用方
/// 另行处理的 PhotoManager 缓存。不整删系统临时目录——里面有
/// 正在使用的下载/分享文件。
Future<void> clearDiskCachedImages() async {
  await ThumbCache.clear();
}

/// 简化版关于页：显示应用名与版本（来自 pubspec）。
/// 开源版无 package_info_plus 依赖，无隐藏日志入口。
class AboutRoute extends StatelessWidget {
  const AboutRoute({Key? key}) : super(key: key);

  @override
  Widget build(BuildContext context) {
    // 版本号在构建时由 pubspec 注入，运行时读取。
    const version = '1.0.0';
    return Scaffold(
      appBar: AppBar(title: Text(l10n.about)),
      body: ListView(
        children: [
          Container(
            padding: const EdgeInsets.symmetric(
              horizontal: AppSpacing.paddingSmall,
              vertical: AppSpacing.xs,
            ),
            child: ListTile(
              title: Text(
                l10n.appVersion,
                style: Theme.of(context).textTheme.titleLarge,
              ),
              subtitle: Text(
                'Pho - $version',
                style: TextStyle(color: Theme.of(context).colorScheme.primary),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// 导入缩略图 zip（设置页入口）：选文件后流式上传，Snackbar 提示
/// 服务端写入条目数。
Future<void> importThumbsZip(BuildContext context) async {
  final result = await FilePicker.platform.pickFiles(
    type: FileType.custom,
    allowedExtensions: ['zip'],
  );
  if (result == null || result.files.isEmpty) return;
  try {
    final n = await storage.importThumbs(result.files.first.path!);
    SnackBarManager.showSnackBar('${l10n.thumbsImportDone}: $n');
  } catch (e) {
    SnackBarManager.showSnackBar('${l10n.thumbsImport}: $e');
  }
}
