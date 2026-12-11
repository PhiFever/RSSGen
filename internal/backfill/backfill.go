// Package backfill 将数据源的完整历史与现有 Miniflux feed 对账。
package backfill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// MinRequestInterval 是历史数据源请求之间允许的最小间隔。
const MinRequestInterval = time.Second

// ValidateRequestInterval 统一校验 CLI 和数据源构造器使用的请求间隔。
func ValidateRequestInterval(interval time.Duration) error {
	if interval < MinRequestInterval {
		return fmt.Errorf("请求间隔不能小于 %s", MinRequestInterval)
	}
	return nil
}

// Action 选择前台回填操作。
type Action string

const (
	ActionList    Action = "list"
	ActionExecute Action = "execute"
	ActionRefresh Action = "refresh"
)

// Request 是一次回填运行的完整调用参数。
type Request struct {
	IncludeCategories []string
	Action            Action
	FeedID            int64
	DryRun            bool
	RangeConfirmed    bool  // 调用方已确认扫描下界或正整数条数上限
	EntryID           int64 // 指定重刷的 Miniflux 条目，零表示整个范围。
}

// Feed 是对账所需的 Miniflux feed 身份信息。
type Feed struct {
	ID      int64
	Title   string
	FeedURL string
}

// Entry 是对账所需的现有 Miniflux 条目标识。
type Entry struct {
	ID   int64
	URL  string
	Hash string
}

// Identity 是从 feed URL 解析出的数据源身份与类别过滤。
type Identity struct {
	SourceID   string
	Categories []string
}

// Candidate 是无需请求完整正文即可发现的数据源条目。
type Candidate struct {
	Content     string // 非空表示正文已随列表返回，Run 不再调用 Detail
	Category    string // 无 category 概念的数据源恒为空串
	ID          string
	Title       string
	Author      string
	URL         string
	PublishedAt time.Time
}

// Page 是数据源翻到的一页。
type Page struct {
	Candidates []Candidate        // 本页候选。
	Skipped    []SkippedCandidate // 重试后仍残缺的条目。
	Cursor     string             // 请求本页的续扫游标；首页或无游标时为空。
}

// SkippedCandidate 记录数据源重试后仍残缺的条目。
type SkippedCandidate struct {
	ID     string // 上游条目 ID。
	Reason string // 跳过原因。
}

// PageFunc 处理一页；返回错误时数据源必须停止并原样返回错误。
type PageFunc func(Page) error

// Scan 报告数量上限截断或出错时的续扫位置；正常结束为零值。
type Scan struct {
	NextCursor string // 截断时为最后保留的动态 ID，出错时为未完成页的请求游标。
	Truncated  bool   // 是否因数量上限提前停止。
}

// Article 是发送到 Miniflux Entry Import 的规范化条目。
type Article struct {
	Title       string
	URL         string
	Author      string
	Content     string
	PublishedAt time.Time
	Status      string
	ExternalID  string
}

// ImportOutcome 记录 Miniflux 的条目导入结果。
type ImportOutcome int

const (
	ImportCreated ImportOutcome = iota + 1
	ImportExisting
	ImportTombstoned
)

// Source 是历史内容源的内部接缝。
type Source interface {
	SupportsRefresh() bool
	FeedIdentity(feedURL string) (Identity, error)
	KnownCategories() []string
	Discover(ctx context.Context, sourceID string, progress ProgressFunc, onPage PageFunc) (Scan, error)
	Detail(ctx context.Context, candidate Candidate) (string, error)
	Comments(ctx context.Context, candidate Candidate) (string, error)
}

// Destination 是 Miniflux 对账与导入的内部接缝。
type Destination interface {
	Update(ctx context.Context, entryID int64, title, content string) error
	Feeds(ctx context.Context) ([]Feed, error)
	Feed(ctx context.Context, feedID int64) (Feed, error)
	Entries(ctx context.Context, feedID, entryID int64) ([]Entry, error)
	Import(ctx context.Context, feedID int64, article Article) (ImportOutcome, error)
}

// Warning 记录不阻断回填的数据源错误。
type Warning struct {
	CandidateID string
	Operation   string
	Err         error
}

// UpdateTarget 是已匹配的 Miniflux 条目，供试跑逐条核对。
type UpdateTarget struct {
	EntryID int64
	URL     string
}

// UpdateFailure 记录未完成的重刷条目及失败阶段。
type UpdateFailure struct {
	UpdateTarget
	CandidateID string
	Operation   string
	Err         error
}

// Result 报告 Run 执行的可观察结果。
type Result struct {
	Updated             int
	PendingUpdates      []UpdateTarget
	UpdateFailures      []UpdateFailure
	MissingByCategory   map[string]int
	Feeds               []Feed
	Feed                Feed
	SourceID            string
	Scanned             int
	Existing            int
	Missing             int
	DuplicateCandidates int
	Imported            int
	DuplicateImports    int
	CommentFailures     int
	MissingOldest       *time.Time
	MissingNewest       *time.Time
	Warnings            []Warning
	ScanNextCursor      string
	ScanTruncated       bool
	ScanInterrupted     bool
	Skipped             []SkippedCandidate // 数据源跳过的残缺条目。
	Tombstoned          int                // Miniflux 因墓碑拒绝导入、已跳过的条目数。
}

// WaitFunc 让测试可以确定性地替换重试等待。
type WaitFunc func(context.Context, time.Duration) error

// ProgressFunc 接收面向前台任务的结构化进度消息；nil 表示静默运行。
type ProgressFunc func(message string, attrs ...any)

// Dependencies 提供两个外部适配器与重试策略。
type Dependencies struct {
	Source         Source
	Destination    Destination
	Progress       ProgressFunc
	MaxAttempts    int
	RetryBaseDelay time.Duration
	Wait           WaitFunc
	// Archive 在写入 Miniflux 前归档正文中的图片并返回改写后的正文；nil 表示不归档。
	Archive func(content, link string, published time.Time) (string, error)
}

// Run 列出可用 feed，或将指定 feed 与数据源完整历史对账。
func Run(ctx context.Context, req Request, deps Dependencies) (Result, error) {
	var result Result
	if deps.Destination == nil {
		return result, fmt.Errorf("缺少 Miniflux 适配器")
	}
	if deps.Source == nil {
		return result, fmt.Errorf("缺少数据源适配器")
	}
	policy := retryPolicyFrom(deps)

	switch req.Action {
	case ActionList:
		feeds, err := retryValue(ctx, policy, deps.Destination.Feeds)
		if err != nil {
			return result, fmt.Errorf("列出 Miniflux feeds: %w", err)
		}
		for _, feed := range feeds {
			if _, err := deps.Source.FeedIdentity(feed.FeedURL); err == nil {
				result.Feeds = append(result.Feeds, feed)
			}
		}
		reportProgress(deps.Progress, "Miniflux feed 列表读取完成", "total", len(feeds), "eligible", len(result.Feeds))
		return result, nil
	case ActionExecute, ActionRefresh:
		if req.EntryID < 0 || (req.EntryID != 0 && req.Action != ActionRefresh) {
			return result, fmt.Errorf("条目 ID 仅适用于指定正整数 ID 的重刷")
		}
		if req.FeedID <= 0 {
			return result, fmt.Errorf("feed ID 必须是正整数")
		}
	default:
		return result, fmt.Errorf("不支持的回填操作 %q", req.Action)
	}
	if req.Action == ActionRefresh {
		if !deps.Source.SupportsRefresh() {
			return result, fmt.Errorf("当前数据源不支持重刷")
		}
		if !req.RangeConfirmed {
			return result, fmt.Errorf("重刷必须确认扫描范围：给出扫描下界或正整数条数上限")
		}
	}

	feed, err := retryValue(ctx, policy, func(ctx context.Context) (Feed, error) {
		return deps.Destination.Feed(ctx, req.FeedID)
	})
	if err != nil {
		return result, fmt.Errorf("获取 Miniflux feed %d: %w", req.FeedID, err)
	}
	if feed.ID != req.FeedID {
		return result, fmt.Errorf("Miniflux feed 响应 ID=%d，与请求 ID=%d 不一致", feed.ID, req.FeedID)
	}
	result.Feed = feed
	identity, err := deps.Source.FeedIdentity(feed.FeedURL)
	if err != nil {
		return result, fmt.Errorf("feed %d 与当前数据源不匹配: %w", req.FeedID, err)
	}
	result.SourceID = identity.SourceID
	reportProgress(deps.Progress, "目标 feed 已解析",
		"feed_id", feed.ID, "feed_title", feed.Title, "source_id", identity.SourceID)

	effective := req.IncludeCategories
	if len(effective) == 0 {
		effective = identity.Categories
	}
	known := deps.Source.KnownCategories()
	if known != nil {
		for _, category := range effective {
			if !slices.Contains(known, category) {
				valid := append([]string(nil), known...)
				sort.Strings(valid)
				return result, fmt.Errorf("非法类别 %q，可用值: %s", category, strings.Join(valid, ", "))
			}
		}
	}

	reportProgress(deps.Progress, "开始读取 Miniflux 现有条目", "feed_id", req.FeedID)
	entries, err := retryValue(ctx, policy, func(ctx context.Context) ([]Entry, error) {
		return deps.Destination.Entries(ctx, req.FeedID, req.EntryID)
	})
	if err != nil {
		return result, fmt.Errorf("读取 feed %d 的现有条目: %w", req.FeedID, err)
	}
	reportProgress(deps.Progress, "Miniflux 现有条目读取完成", "feed_id", req.FeedID, "entries", len(entries))
	reportProgress(deps.Progress, "开始扫描数据源完整历史", "source_id", identity.SourceID)
	state := newReconciliation(entries)
	pageNumber := 0
	var pageErr error
	processPage := func(page Page) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageNumber++
		result.Skipped = append(result.Skipped, page.Skipped...)
		candidates := page.Candidates

		// 未知类别不拦截：RSS 路径会照常发布这类条目，回填必须与之一致。
		// known == nil 表示该数据源没有类别概念，此时按类别过滤只会把候选清空。
		if known != nil && len(effective) > 0 {
			filtered := make([]Candidate, 0, len(candidates))
			for _, candidate := range candidates {
				if !slices.Contains(effective, candidate.Category) {
					continue
				}
				filtered = append(filtered, candidate)
			}
			candidates = filtered
		}

		missing, matched, err := state.reconcile(candidates, &result)
		if err != nil {
			return err
		}
		work := make([]matchedCandidate, 0, len(missing))
		if req.Action == ActionRefresh {
			work = matched
			for _, match := range matched {
				if match.EntryID <= 0 {
					return fmt.Errorf("重刷文章 %s 缺少有效的 Miniflux 条目 ID", match.Candidate.ID)
				}
				if req.DryRun {
					result.PendingUpdates = append(result.PendingUpdates, UpdateTarget{EntryID: match.EntryID, URL: match.Candidate.URL})
				}
			}
		} else {
			for _, candidate := range missing {
				work = append(work, matchedCandidate{Candidate: candidate})
			}
		}
		if req.DryRun {
			work = nil
		}

		for index, match := range work {
			if err := ctx.Err(); err != nil {
				return err
			}
			itemCtx := context.WithoutCancel(ctx)
			candidate := match.Candidate
			current := index + 1
			message := "开始处理缺失条目"
			if req.Action == ActionRefresh {
				message = "开始重刷条目"
			}
			reportProgress(deps.Progress, message,
				"page", pageNumber, "current", current, "total", len(work), "post_id", candidate.ID, "title", candidate.Title)
			failUpdate := func(operation string, cause error) error {
				result.UpdateFailures = append(result.UpdateFailures, UpdateFailure{
					UpdateTarget: UpdateTarget{EntryID: match.EntryID, URL: candidate.URL},
					CandidateID:  candidate.ID, Operation: operation, Err: cause,
				})
				return fmt.Errorf("重刷文章 %s（Miniflux 条目 %d）%s: %w", candidate.ID, match.EntryID, operation, cause)
			}
			content := candidate.Content
			if content == "" {
				content, err = retryValue(itemCtx, policy, func(ctx context.Context) (string, error) {
					return deps.Source.Detail(ctx, candidate)
				})
				if err != nil {
					if req.Action == ActionRefresh {
						return failUpdate("detail", err)
					}
					return fmt.Errorf("获取文章 %s 详情: %w", candidate.ID, err)
				}
			}

			comments, commentErr := retryValue(itemCtx, policy, func(ctx context.Context) (string, error) {
				return deps.Source.Comments(ctx, candidate)
			})
			if commentErr != nil {
				result.CommentFailures++
				if req.Action == ActionRefresh {
					_ = failUpdate("comments", commentErr)
					continue
				}
				result.Warnings = append(result.Warnings, Warning{
					CandidateID: candidate.ID,
					Operation:   "comments",
					Err:         commentErr,
				})
			} else {
				content = appendContent(content, comments)
			}
			if deps.Archive != nil && content != "" {
				content, err = deps.Archive(content, candidate.URL, candidate.PublishedAt)
				if err != nil {
					if req.Action == ActionRefresh {
						return failUpdate("media", err)
					}
					return fmt.Errorf("归档文章 %s 的图片: %w", candidate.ID, err)
				}
			}
			if req.Action == ActionRefresh {
				if content == "" {
					return failUpdate("content", fmt.Errorf("正文为空，Miniflux 不会覆盖空字符串字段"))
				}
				_, err := retryValue(itemCtx, policy, func(ctx context.Context) (struct{}, error) {
					return struct{}{}, deps.Destination.Update(ctx, match.EntryID, candidate.Title, content)
				})
				if err != nil {
					return failUpdate("update", err)
				}
				result.Updated++
				reportProgress(deps.Progress, "条目重刷完成", "page", pageNumber, "current", current, "total", len(work),
					"post_id", candidate.ID, "entry_id", match.EntryID, "updated", result.Updated)
				continue
			}

			article := Article{
				Title:       candidate.Title,
				URL:         candidate.URL,
				Author:      candidate.Author,
				Content:     content,
				PublishedAt: candidate.PublishedAt,
				Status:      "unread",
				ExternalID:  candidate.ID,
			}
			outcome, err := retryValue(itemCtx, policy, func(ctx context.Context) (ImportOutcome, error) {
				return deps.Destination.Import(ctx, req.FeedID, article)
			})
			if err != nil {
				return fmt.Errorf("导入文章 %s: %w", candidate.ID, err)
			}
			var outcomeName string
			switch outcome {
			case ImportCreated:
				result.Imported++
				outcomeName = "created"
			case ImportExisting:
				result.DuplicateImports++
				outcomeName = "existing"
			case ImportTombstoned:
				result.Tombstoned++
				outcomeName = "tombstoned"
			default:
				return fmt.Errorf("导入文章 %s: 未知导入结果 %d", candidate.ID, outcome)
			}
			reportProgress(deps.Progress, "缺失条目处理完成",
				"page", pageNumber, "current", current, "total", len(missing), "post_id", candidate.ID, "outcome", outcomeName,
				"imported", result.Imported, "duplicate_imports", result.DuplicateImports, "tombstoned", result.Tombstoned,
				"comment_failures", result.CommentFailures)
		}

		countKey, count := "imported", result.Imported
		if req.Action == ActionRefresh {
			countKey, count = "updated", result.Updated
		}
		reportProgress(deps.Progress, "本页历史处理完成", "page", pageNumber, "missing", len(missing), countKey, count)
		return ctx.Err()
	}
	scan, err := deps.Source.Discover(ctx, identity.SourceID, deps.Progress, func(page Page) error {
		pageErr = processPage(page)
		return pageErr
	})
	result.ScanNextCursor = scan.NextCursor
	result.ScanTruncated = scan.Truncated
	if err == nil {
		return result, nil
	}
	result.ScanTruncated = true
	if ctx.Err() != nil {
		result.ScanInterrupted = true
		return result, nil
	}
	if pageErr != nil {
		return result, err
	}
	return result, fmt.Errorf("扫描数据源历史: %w", err)
}

func reportProgress(progress ProgressFunc, message string, attrs ...any) {
	if progress != nil {
		progress(message, attrs...)
	}
}

type matchedCandidate struct {
	Candidate Candidate
	EntryID   int64
}

type reconciliation struct {
	existingURLs   map[string]int64
	existingHashes map[string]int64
	seenIDs        map[string]struct{}
	seenEntries    map[int64]bool
}

func newReconciliation(entries []Entry) *reconciliation {
	existingURLs := make(map[string]int64, len(entries))
	existingHashes := make(map[string]int64, len(entries))
	for _, entry := range entries {
		if entry.URL != "" {
			existingURLs[entry.URL] = entry.ID
		}
		if entry.Hash != "" {
			existingHashes[strings.ToLower(entry.Hash)] = entry.ID
		}
	}

	return &reconciliation{existingURLs, existingHashes, make(map[string]struct{}), make(map[int64]bool)}
}

func (r *reconciliation) reconcile(candidates []Candidate, result *Result) ([]Candidate, []matchedCandidate, error) {
	unique := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate.ID) == "" {
			return nil, nil, fmt.Errorf("数据源历史包含缺少稳定 ID 的条目")
		}
		if _, ok := r.seenIDs[candidate.ID]; ok {
			result.DuplicateCandidates++
			continue
		}
		r.seenIDs[candidate.ID] = struct{}{}
		unique = append(unique, candidate)
	}
	sort.SliceStable(unique, func(i, j int) bool {
		return unique[i].PublishedAt.After(unique[j].PublishedAt)
	})

	result.Scanned += len(unique)
	missing := make([]Candidate, 0, len(unique))
	var matched []matchedCandidate
	for _, candidate := range unique {
		entryID, urlExists := r.existingURLs[candidate.URL]
		hashID, hashExists := r.existingHashes[externalIDHash(candidate.ID)]
		if urlExists || hashExists {
			result.Existing++
			if hashExists {
				entryID = hashID
			}
			if !r.seenEntries[entryID] {
				matched = append(matched, matchedCandidate{Candidate: candidate, EntryID: entryID})
				r.seenEntries[entryID] = true
			}
			continue
		}
		missing = append(missing, candidate)
		if candidate.Category != "" {
			if result.MissingByCategory == nil {
				result.MissingByCategory = make(map[string]int)
			}
			result.MissingByCategory[candidate.Category]++
		}
		result.Missing++
		if candidate.PublishedAt.IsZero() {
			continue
		}
		if result.MissingOldest == nil || candidate.PublishedAt.Before(*result.MissingOldest) {
			t := candidate.PublishedAt
			result.MissingOldest = &t
		}
		if result.MissingNewest == nil || candidate.PublishedAt.After(*result.MissingNewest) {
			t := candidate.PublishedAt
			result.MissingNewest = &t
		}
	}
	return missing, matched, nil
}

// FeedIdentityFromURL 校验 RSSGen feed 路径并解码单段数据源 ID。
func FeedIdentityFromURL(feedURL, routeName string) (Identity, error) {
	u, err := url.Parse(feedURL)
	if err != nil {
		return Identity{}, fmt.Errorf("解析 feed_url: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return Identity{}, fmt.Errorf("feed_url 必须是绝对 URL")
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) != 3 || parts[0] != "feed" || parts[1] != routeName || parts[2] == "" {
		return Identity{}, fmt.Errorf("feed_url 路径必须是 /feed/%s/{source_id}", routeName)
	}
	slug, err := url.PathUnescape(parts[2])
	if err != nil {
		return Identity{}, fmt.Errorf("解码数据源 ID: %w", err)
	}
	if slug == "" || strings.Contains(slug, "/") {
		return Identity{}, fmt.Errorf("数据源 ID 必须是单个非空路径段")
	}
	return Identity{SourceID: slug, Categories: ParseCategories(u.Query().Get("include"))}, nil
}

// ParseCategories 按 include 约定解析类别：逗号分隔、去空白、丢弃空串、去重并排序。
func ParseCategories(raw string) []string {
	var categories []string
	for _, category := range strings.Split(raw, ",") {
		category = strings.TrimSpace(category)
		if category != "" && !slices.Contains(categories, category) {
			categories = append(categories, category)
		}
	}
	sort.Strings(categories)
	return categories
}

func externalIDHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func appendContent(content, extra string) string {
	if strings.TrimSpace(extra) == "" {
		return content
	}
	if strings.TrimSpace(content) == "" {
		return extra
	}
	return strings.TrimRight(content, "\n") + "\n\n" + extra
}

type retryPolicy struct {
	maxAttempts int
	baseDelay   time.Duration
	wait        WaitFunc
}

func retryPolicyFrom(deps Dependencies) retryPolicy {
	maxAttempts := deps.MaxAttempts
	if maxAttempts <= 0 || maxAttempts > 3 {
		maxAttempts = 3
	}
	baseDelay := deps.RetryBaseDelay
	if baseDelay <= 0 {
		baseDelay = time.Second
	}
	wait := deps.Wait
	if wait == nil {
		wait = waitContext
	}
	return retryPolicy{maxAttempts: maxAttempts, baseDelay: baseDelay, wait: wait}
}

func retryValue[T any](ctx context.Context, policy retryPolicy, operation func(context.Context) (T, error)) (T, error) {
	var zero T
	var lastErr error
	for attempt := 0; attempt < policy.maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		value, err := operation(ctx)
		if err == nil {
			return value, nil
		}
		lastErr = err
		// 本地 HTTP 客户端超时也满足 errors.Is(err, context.DeadlineExceeded)，
		// 是否因调用方取消而放弃重试，必须以 ctx 自身状态为准。
		if ctx.Err() != nil {
			return zero, err
		}
		if attempt+1 < policy.maxAttempts {
			delay := policy.baseDelay * time.Duration(1<<attempt)
			if err := policy.wait(ctx, delay); err != nil {
				return zero, err
			}
		}
	}
	return zero, lastErr
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
