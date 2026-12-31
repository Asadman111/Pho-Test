import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:img_syncer/design_tokens.dart';
import 'package:img_syncer/event_bus.dart';
import 'package:img_syncer/global.dart';
import 'package:img_syncer/proto/img_syncer.pbgrpc.dart';
import 'package:img_syncer/state_model.dart';
import 'package:img_syncer/storage/storage.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// 本地文件夹表单（桌面端主形态）：原生选择文件夹作为存储根，
/// 导入/浏览/下载全部走本地 Drive，无需网络协议。
class LocalForm extends StatefulWidget {
  const LocalForm({Key? key}) : super(key: key);

  @override
  LocalFormState createState() => LocalFormState();
}

class LocalFormState extends State<LocalForm> {
  TextEditingController? rootPathController;
  bool testSuccess = false;
  String? errormsg;

  @override
  void initState() {
    super.initState();
    rootPathController = TextEditingController();
    SharedPreferences.getInstance().then((prefs) {
      final root = prefs.getString("local_root");
      if (root != null && mounted) {
        rootPathController!.text = root;
      }
    });
  }

  @override
  void dispose() {
    rootPathController?.dispose();
    super.dispose();
  }

  Future<void> pickFolder() async {
    final picked = await FilePicker.platform.getDirectoryPath();
    if (picked != null && mounted) {
      setState(() {
        rootPathController!.text = picked;
        testSuccess = false;
      });
    }
  }

  Future<void> testStorage() async {
    final root = rootPathController!.text;
    if (root.isEmpty) {
      setState(() => errormsg = "Folder path is empty");
      return;
    }
    try {
      final rsp =
          await storage.cli.setDriveLocal(SetDriveLocalRequest(root: root));
      if (!mounted) return;
      if (!rsp.success) {
        setState(() => errormsg = rsp.message);
        return;
      }
      setState(() => testSuccess = true);
    } catch (e) {
      if (!mounted) return;
      setState(() => errormsg = e.toString());
    }
  }

  void showErrorDialog(String msg) {
    showDialog<String>(
      context: context,
      builder: (BuildContext context) => AlertDialog(
        title: Text(l10n.connectFailed),
        content: Text(msg),
        actions: <Widget>[
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('OK'),
          ),
        ],
      ),
    );
  }

  Widget testStorageButton() {
    return Container(
      width: 180,
      padding: EdgeInsets.symmetric(
          horizontal: AppSpacing.paddingLarge,
          vertical: AppSpacing.paddingSmall),
      child: FilledButton.tonal(
        onPressed: () {
          testStorage().then((value) {
            if (testSuccess) {
              SnackBarManager.showSnackBar(l10n.testSuccess);
            } else if (errormsg != null) {
              showErrorDialog(errormsg!);
            }
          });
        },
        child: Text(l10n.testStorage),
      ),
    );
  }

  Widget saveButton() {
    return Container(
      width: 150,
      padding: EdgeInsets.symmetric(
          horizontal: AppSpacing.paddingLarge,
          vertical: AppSpacing.paddingSmall),
      child: FilledButton(
        onPressed: testSuccess
            ? () {
                final root = rootPathController!.text;
                SharedPreferences.getInstance().then((prefs) {
                  prefs.setString("local_root", root);
                  prefs.setString("drive", driveName[Drive.local]!);
                });
                settingModel.setRemoteStorageSetted(true);
                assetModel.remoteLastError = null;
                eventBus.fire(RemoteRefreshEvent(refreshUnSync: true));
                Navigator.pop(context);
              }
            : null,
        child: Text(l10n.save),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    return Column(
      children: [
        Container(
          padding: EdgeInsets.symmetric(
              horizontal: AppSpacing.paddingLarge,
              vertical: AppSpacing.paddingSmall),
          child: TextFormField(
            controller: rootPathController,
            enableInteractiveSelection: true,
            decoration: InputDecoration(
              border: const OutlineInputBorder(),
              labelText: l10n.rootPath,
              helperText: "eg: E:\\100OLYMP",
              suffixIcon: IconButton(
                icon: const Icon(Icons.folder_open),
                onPressed: pickFolder,
              ),
            ),
          ),
        ),
        Row(
          mainAxisAlignment: MainAxisAlignment.center,
          children: [
            testStorageButton(),
            saveButton(),
          ],
        )
      ],
    );
  }
}
