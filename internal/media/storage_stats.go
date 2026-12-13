package media

import (
	"sort"
	"strconv"
	"strings"
)

// rootDirBucket 是媒体根目录下散文件（相对路径不含分隔符）的归桶名称。
const rootDirBucket = "根目录"

// 内容维度的归桶名与展示上限。
const (
	unknownStorageYear = "未知"  // 无元信息或年份不可解析
	uncategorizedGenre = "未分类" // 无元信息或类型列表为空
	storageDimLimit    = 10    // 年份/类型/目录层级各自的展示上限（未知/未分类不占名额）
)

// StorageStats 是全库存储占用的内存快照，全部由基本类型组成，不依赖展示层。
type StorageStats struct {
	TotalSize  int64            // 全库视频字节总数
	TotalCount int              // 全库视频文件总数
	DirCount   int              // 一级目录桶数量（含「根目录」桶）
	Dirs       []StorageBucket  // 按一级目录聚合，按 Size 降序、Name 升序排列
	Exts       []StorageBucket  // 按扩展名聚合，按 Size 降序、Name 升序排列
	Years      []StorageBucket  // 按年份聚合（「未知」固定置末）
	Genres     []StorageBucket  // 按主类型聚合（「未分类」固定置末）
	DeepDirs   []StorageBucket  // 按完整父目录路径聚合，取 Top storageDimLimit
	Duplicates []DuplicateGroup // 疑似重复组，按组 Size 降序、Name 升序排列
}

// StorageBucket 是一个目录/扩展名桶的聚合值。
type StorageBucket struct {
	Name  string // 目录名或扩展名（如 ".mkv"）
	Count int    // 桶内视频文件数
	Size  int64  // 桶内字节总数
}

// DuplicateGroup 是一组疑似重复视频：去扩展名后的 Name 相同且字节数 Size 完全一致。
type DuplicateGroup struct {
	Name   string   // 去扩展名后的文件名
	Size   int64    // 组内单个文件的字节数（同组必然相等）
	Videos []*Video // 组内视频，按 RelPath 升序排列
}

// dupKey 是重复检测的分组键，用结构体而非拼接字符串，避免文件名内含分隔符造成碰撞。
type dupKey struct {
	name string
	size int64
}

// StorageStats 在单次读锁快照内聚合全库存储占用。
// map 遍历本身无序，所有输出切片都显式排序以保证结果确定性。
func (l *Library) StorageStats() StorageStats {
	l.mu.RLock()
	defer l.mu.RUnlock()

	stats := StorageStats{
		Dirs:       make([]StorageBucket, 0),
		Exts:       make([]StorageBucket, 0),
		Duplicates: make([]DuplicateGroup, 0),
	}

	dirMap := make(map[string]*StorageBucket)
	extMap := make(map[string]*StorageBucket)
	yearMap := make(map[string]*StorageBucket)
	genreMap := make(map[string]*StorageBucket)
	deepDirMap := make(map[string]*StorageBucket)
	dupMap := make(map[dupKey][]*Video)

	for _, v := range l.videos {
		stats.TotalCount++
		stats.TotalSize += v.Size

		// 目录桶：只取相对路径的第一段；不含分隔符的根目录散文件归入「根目录」。
		dirName := rootDirBucket
		if i := strings.IndexByte(v.RelPath, '/'); i >= 0 {
			dirName = v.RelPath[:i]
		}
		accumulateStorageBucket(dirMap, dirName, v.Size)

		// 扩展名桶：Ext 在扫描时已统一为小写。
		accumulateStorageBucket(extMap, v.Ext, v.Size)

		// 内容维度：年份取 YearInt()，类型取第一个非空类型作主类型；缺失时落归桶名。
		md := l.metadata[v.ID]
		yearName := unknownStorageYear
		if year, ok := md.YearInt(); ok {
			yearName = strconv.Itoa(year)
		}
		accumulateStorageBucket(yearMap, yearName, v.Size)

		genreName := uncategorizedGenre
		if md != nil {
			for _, g := range md.Genres {
				if g = strings.TrimSpace(g); g != "" {
					genreName = g
					break
				}
			}
		}
		accumulateStorageBucket(genreMap, genreName, v.Size)

		// 目录层级：取完整父目录路径，根目录散文件归入「根目录」。
		deepDir := rootDirBucket
		if i := strings.LastIndexByte(v.RelPath, '/'); i >= 0 {
			deepDir = v.RelPath[:i]
		}
		accumulateStorageBucket(deepDirMap, deepDir, v.Size)

		key := dupKey{name: v.Name, size: v.Size}
		dupMap[key] = append(dupMap[key], v)
	}

	for _, b := range dirMap {
		stats.Dirs = append(stats.Dirs, *b)
	}
	for _, b := range extMap {
		stats.Exts = append(stats.Exts, *b)
	}

	// 仅保留成员数不少于 2 的分组，单文件组不构成疑似重复。
	for key, videos := range dupMap {
		if len(videos) < 2 {
			continue
		}
		sort.Slice(videos, func(i, j int) bool { return videos[i].RelPath < videos[j].RelPath })
		stats.Duplicates = append(stats.Duplicates, DuplicateGroup{
			Name:   key.name,
			Size:   key.size,
			Videos: videos,
		})
	}

	// 桶与重复组统一按 Size 降序、Name 升序排列，保证输出确定。
	sortStorageBuckets(stats.Dirs)
	sortStorageBuckets(stats.Exts)
	stats.Years = finalizeStorageDim(yearMap, unknownStorageYear)
	stats.Genres = finalizeStorageDim(genreMap, uncategorizedGenre)
	stats.DeepDirs = topStorageBuckets(deepDirMap, storageDimLimit)
	sort.Slice(stats.Duplicates, func(i, j int) bool {
		if stats.Duplicates[i].Size == stats.Duplicates[j].Size {
			return stats.Duplicates[i].Name < stats.Duplicates[j].Name
		}
		return stats.Duplicates[i].Size > stats.Duplicates[j].Size
	})

	stats.DirCount = len(stats.Dirs)
	return stats
}

// accumulateStorageBucket 把一个文件的字节数累加到命名桶，桶不存在时创建。
func accumulateStorageBucket(m map[string]*StorageBucket, name string, size int64) {
	b, ok := m[name]
	if !ok {
		b = &StorageBucket{Name: name}
		m[name] = b
	}
	b.Count++
	b.Size += size
}

// sortStorageBuckets 按 Size 降序 → Name 升序排序桶切片（所有桶共用口径）。
func sortStorageBuckets(items []StorageBucket) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Size == items[j].Size {
			return items[i].Name < items[j].Name
		}
		return items[i].Size > items[j].Size
	})
}

// finalizeStorageDim 把命名桶转成展示切片：已知桶按 Size 降序排、截断到上限，
// 归桶（「未知」/「未分类」）不占名额且固定置末。
func finalizeStorageDim(m map[string]*StorageBucket, fallback string) []StorageBucket {
	known := make([]StorageBucket, 0, len(m))
	var fallbackBucket *StorageBucket
	for name, b := range m {
		if name == fallback {
			fallbackBucket = b
			continue
		}
		known = append(known, *b)
	}
	sortStorageBuckets(known)
	if len(known) > storageDimLimit {
		known = known[:storageDimLimit]
	}
	out := known
	if fallbackBucket != nil {
		out = append(out, *fallbackBucket)
	}
	return out
}

// topStorageBuckets 排序后按 limit 截断；limit <= 0 表示不限制。
func topStorageBuckets(m map[string]*StorageBucket, limit int) []StorageBucket {
	out := make([]StorageBucket, 0, len(m))
	for _, b := range m {
		out = append(out, *b)
	}
	sortStorageBuckets(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
