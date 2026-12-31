import 'dart:io';
import 'dart:typed_data';

import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';

/// 缩略图磁盘缓存：把远端缩略图按路径镜像存放到系统缓存目录
/// （pho-thumbs/...）下。命中后云端相册浏览不再走网络。
///
/// ponytail: 无 LRU/容量上限——目录位于系统缓存区（OS 可自行回收），
/// 且设置页"清除缓存"会整目录清空。若观察到无限膨胀，再按 atime
/// 加清理任务。
class ThumbCache {
  static Directory? _dir;

  static Future<Directory> _cacheDir() async {
    if (_dir == null) {
      final base = await getApplicationCacheDirectory();
      _dir = Directory(p.join(base.path, 'pho-thumbs'));
      if (!await _dir!.exists()) {
        await _dir!.create(recursive: true);
      }
    }
    return _dir!;
  }

  /// 远端相对路径 → 缓存文件。镜像目录结构；规整分隔符并丢弃
  /// 空段 / "." / ".." 段，防止路径穿越写出缓存目录。
  static File? _resolve(Directory dir, String path) {
    final parts = path
        .replaceAll('\\', '/')
        .split('/')
        .where((s) => s.isNotEmpty && s != '.' && s != '..')
        .toList();
    if (parts.isEmpty) return null;
    return File(p.joinAll([dir.path, ...parts]));
  }

  static Future<Uint8List?> get(String path) async {
    try {
      final dir = await _cacheDir();
      final f = _resolve(dir, path);
      if (f == null || !await f.exists()) return null;
      return await f.readAsBytes();
    } catch (_) {
      return null; // 缓存故障不影响功能，回源网络
    }
  }

  static Future<void> put(String path, Uint8List data) async {
    try {
      final dir = await _cacheDir();
      final f = _resolve(dir, path);
      if (f == null) return;
      await f.create(recursive: true);
      await f.writeAsBytes(data);
    } catch (_) {
      // 写缓存失败可忽略
    }
  }

  /// "清除缓存"用：整目录删除。
  static Future<void> clear() async {
    try {
      final dir = await _cacheDir();
      _dir = null;
      await dir.delete(recursive: true);
    } catch (_) {}
  }
}
