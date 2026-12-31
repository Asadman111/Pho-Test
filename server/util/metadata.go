// Package util 的 EXIF 元数据提取（原 imgmanager/metadata.go，
// 移到此处供 imgmanager 与 catalog 共用，避免包导入环）。
package util

import (
	"errors"
	"fmt"

	"github.com/dsoprea/go-exif/v3"
	exifcommon "github.com/dsoprea/go-exif/v3/common"
)

type ImageMetadata struct {
	Model            string
	Datetime         string
	CreateDate       string
	DateTimeOriginal string
	ModifyDate       string
	// Orientation EXIF 方向标签（1-8；缺失/0 视为 1=正常）。
	// 手机竖拍常为 6/8，缩略图生成需据此旋转，否则侧倒。
	Orientation int
}

func GetImageMetadata(content []byte) (ImageMetadata, error) {
	rawExif, err := exif.SearchAndExtractExif(content)
	if err != nil {
		return ImageMetadata{}, err
	}
	ifdMapping, err := exifcommon.NewIfdMappingWithStandard()
	if err != nil {
		return ImageMetadata{}, err
	}
	ti := exif.NewTagIndex()
	_, index, err := exif.Collect(ifdMapping, ti, rawExif)
	if err != nil {
		return ImageMetadata{}, err
	}
	rootIfd := index.RootIfd
	// for _, v := range rootIfd.DumpTags() {
	// 	log.Println(v.TagName())
	// }
	im := ImageMetadata{}
	im.Model, _ = getExifValue(rootIfd, "Model")
	im.Datetime, _ = getExifValue(rootIfd, "DateTime")
	im.CreateDate, _ = getExifValue(rootIfd, "CreateDate")
	im.DateTimeOriginal, _ = getExifValue(rootIfd, "DateTimeOriginal")
	im.ModifyDate, _ = getExifValue(rootIfd, "ModifyDate")
	// Orientation 缺失时保持 0（调用方视为正常方向）
	im.Orientation, _ = getExifInt(rootIfd, "Orientation")

	return im, nil
}

func getExifInt(rootIfd *exif.Ifd, name string) (int, error) {
	results, err := rootIfd.FindTagWithName(name)
	if err != nil {
		return 0, err
	}
	if len(results) != 1 {
		return 0, errors.New("there wasn't exactly one result of img metadata[" + name + "]")
	}
	value, err := results[0].Value()
	if err != nil {
		return 0, err
	}
	switch v := value.(type) {
	case int:
		return v, nil
	case int16:
		return int(v), nil
	case int32:
		return int(v), nil
	case uint16:
		return int(v), nil
	}
	return 0, fmt.Errorf("unsupported exif type %T for %s", value, name)
}

func getExifValue(rootIfd *exif.Ifd, name string) (string, error) {
	results, err := rootIfd.FindTagWithName(name)
	if err != nil {
		return "", err
	}
	if len(results) != 1 {
		return "", errors.New("there wasn't exactly one result of img metadata[" + name + "]")
	}
	value, err := results[0].Value()
	if err != nil {
		return "", err
	}
	var strValue string
	if str, ok := value.(string); ok {
		strValue = str
	}
	return strValue, nil
}
