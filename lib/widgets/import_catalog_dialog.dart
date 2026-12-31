import 'dart:async';

import 'package:flutter/material.dart';
import 'package:img_syncer/global.dart';
import 'package:img_syncer/storage/storage.dart';

/// 目录库导入对话框：启动扫描 + 每秒轮询进度。
/// 移动端设置页与桌面端设置页共用。
void showImportCatalogDialog(BuildContext context) {
  showDialog<void>(
    context: context,
    builder: (context) => const ImportCatalogDialog(),
  );
}

class ImportCatalogDialog extends StatefulWidget {
  const ImportCatalogDialog({Key? key}) : super(key: key);

  @override
  State<ImportCatalogDialog> createState() => _ImportCatalogDialogState();
}

class _ImportCatalogDialogState extends State<ImportCatalogDialog> {
  Timer? _timer;
  Map<String, dynamic>? _status;
  bool _startFailed = false;

  @override
  void initState() {
    super.initState();
    _poll();
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  Future<void> _poll() async {
    _timer?.cancel();
    final st = await storage.importStatus();
    if (!mounted) return;
    setState(() => _status = st);
    if (st?['running'] == true) {
      _timer = Timer(const Duration(seconds: 1), _poll);
    }
  }

  Future<void> _start() async {
    setState(() => _startFailed = false);
    final ok = await storage.startImport();
    if (!mounted) return;
    if (!ok) {
      setState(() => _startFailed = true);
      return;
    }
    await _poll();
  }

  @override
  Widget build(BuildContext context) {
    final st = _status;
    final thumbs = (st?['thumbs'] ?? 0) as int;
    final running = st?['running'] == true;
    final done = st?['done'] == true && !running;
    final colorScheme = Theme.of(context).colorScheme;
    return AlertDialog(
      title: Text(l10n.importCatalog),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(l10n.importCatalogDesc),
          const SizedBox(height: 12),
          if (running) ...[
            Text(l10n.importRunning),
            const SizedBox(height: 8),
            const LinearProgressIndicator(),
            const SizedBox(height: 8),
          ],
          if (st != null)
            Text('${l10n.importScanned}: ${st['scanned'] ?? 0}    '
                '${l10n.importIndexed}: ${st['inserted'] ?? 0}    '
                '${l10n.importFailedCount}: ${st['failed'] ?? 0}'
                '${thumbs > 0 ? '    ${l10n.importThumbs}: $thumbs' : ''}'),
          if (done) ...[
            const SizedBox(height: 4),
            Text(l10n.importDone, style: TextStyle(color: colorScheme.primary)),
          ],
          if (st?['lastErr'] != null)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text('${st!['lastErr']}',
                  style: TextStyle(color: colorScheme.error)),
            ),
          if (_startFailed)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(l10n.importNotReady,
                  style: TextStyle(color: colorScheme.error)),
            ),
        ],
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l10n.cancel),
        ),
        FilledButton(
          onPressed: running ? null : _start,
          child: Text(l10n.importStart),
        ),
      ],
    );
  }
}
