import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';

import 'package:img_syncer/global.dart';
import 'package:img_syncer/setting_storage_route.dart';
import 'package:img_syncer/storage/storage.dart';
import 'package:img_syncer/widgets/import_catalog_dialog.dart';
import 'package:img_syncer/widgets/import_catalog_dialog.dart';

class SettingRoute extends StatefulWidget {
  const SettingRoute({Key? key}) : super(key: key);

  @override
  _SettingRouteState createState() => _SettingRouteState();
}

class _SettingRouteState extends State<SettingRoute> {
  @override
  Widget build(BuildContext context) {
    return Column(
      mainAxisAlignment: MainAxisAlignment.start,
      crossAxisAlignment: CrossAxisAlignment.center,
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 5, 20, 5),
          child: Row(
            children: [
              Text(l10n.settings, style: Theme.of(context).textTheme.titleLarge)
            ],
          ),
        ),
        const Divider(height: 5),
        Expanded(
          child: SizedBox(
            width: 500,
            child: ListView(
              children: [
                const SizedBox(height: 10),
                ListTile(
                  leading: const Icon(Icons.cloud_outlined),
                  title: Text(l10n.storageSetting,
                      style: Theme.of(context).textTheme.titleLarge),
                  subtitle: Text(l10n.desktopStorageSettingDesc,
                      style: Theme.of(context).textTheme.bodySmall?.copyWith(
                            color:
                                Theme.of(context).colorScheme.onSurfaceVariant,
                          )),
                  onTap: () => showDialog(
                    context: context,
                    builder: (context) => const Dialog(
                      child: SizedBox(
                        width: 500,
                        child: SettingStorageRouteBody(),
                      ),
                    ),
                  ),
                ),
                ListTile(
                  leading: const Icon(Icons.storage),
                  title: Text(l10n.importCatalog,
                      style: Theme.of(context).textTheme.titleLarge),
                  subtitle: Text(l10n.importCatalogDesc,
                      style: Theme.of(context).textTheme.bodySmall?.copyWith(
                            color:
                                Theme.of(context).colorScheme.onSurfaceVariant,
                          )),
                  onTap: () => showImportCatalogDialog(context),
                ),
                ListTile(
                  leading: const Icon(Icons.archive_outlined),
                  title: Text(l10n.thumbsExport,
                      style: Theme.of(context).textTheme.titleLarge),
                  subtitle: Text(l10n.thumbsExportDesc,
                      style: Theme.of(context).textTheme.bodySmall?.copyWith(
                            color:
                                Theme.of(context).colorScheme.onSurfaceVariant,
                          )),
                  onTap: () => exportThumbsZip(context),
                ),

                // const Divider(height: 10),
                // ListTile(
                //   leading: const Icon(Icons.info),
                //   title: Text(l10n.about, style: const TextStyle(fontSize: 18)),
                //   onTap: () => showDialog(
                //     context: context,
                //     builder: (context) => const Dialog(
                //       child: SizedBox(
                //         width: 500,
                //         child: AboutRoute(),
                //       ),
                //     ),
                //   ),
                // ),
              ],
            ),
          ),
        ),
      ],
    );
  }
}

/// 导出本机缩略图缓存为 zip（设置页入口）：选保存位置后流式写盘，
/// 完成/失败都走 Snackbar。跨设备迁移：导出包拷到新设备导入即可，
/// 不必等新设备逐张走网络在线生成缩略图。
Future<void> exportThumbsZip(BuildContext context) async {
  final dest = await FilePicker.platform.saveFile(
    dialogTitle: l10n.thumbsExport,
    fileName: 'pho-thumbs.zip',
  );
  if (dest == null) return;
  try {
    final bytes = await storage.exportThumbs(dest);
    SnackBarManager.showSnackBar(
      '${l10n.thumbsExportDone} '
      '(${(bytes / 1024 / 1024).toStringAsFixed(1)} MB)',
    );
  } catch (e) {
    SnackBarManager.showSnackBar('${l10n.thumbsExport}: $e');
  }
}
