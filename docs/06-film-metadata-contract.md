# 影视资料与评分接口数据契约

状态：接口数据契约。豆瓣详情、TMDB 电影与剧集资料、两来源的受控海报读取及豆瓣／IMDb／烂番茄评分已实现。用于 moonshot-tv（月映影视站）接入；不改变现有 `/ykt/*` 接口。

## 职责和范围

dapi-go 负责从指定来源获取、校验并解析结构化资料，向影视站返回各来源的独立结果。影视站负责作品匹配、资料入库、定时调用、发布门槛、异常审核和前台展示。资源站只提供播放链接，不进入本接口的基础资料或评分。

来源包括豆瓣影片详情、豆瓣评分、TMDB 资料、IMDb 评分和烂番茄影评人评分；电影与剧集的推荐候选发现接口见下表。TMDB 通过独立路由供影视站调用：影视站仅在确认豆瓣**整部未收录**后，才按现有规则使用 TMDB；豆瓣条目存在但缺字段、请求失败或解析失败时，不得用 TMDB 补字段。三站评分彼此独立，也不得用 TMDB 评分冒充。

优先使用来源可用的官方接口或数据文件；网页资料可先尝试普通 HTTP 请求并验证正文。是否需要浏览器作为备用读取方式由实测决定，接口调用方不依赖浏览器实现细节。换成独立服务并不能自动解决来源限制访问。

## 建议的最小只读路由

| 路由 | 输入 | 返回 |
| --- | --- | --- |
| `GET /metadata/douban/{subjectId}` | 豆瓣纯数字 subject ID | 该条目的基础资料；补充页受限时标记 `partial`，不混入其他站字段 |
| `GET /metadata/discover/douban/{movie\|tv}?start=0&count=50` | 类型、偏移与条数 | 推荐候选 ID、类型、年份、报告总数及 `scope: recommendations`；不保证全量覆盖 |
| `GET /metadata/ratings/douban/{subjectId}` | 豆瓣 subject ID | 豆瓣 10 分制评分与评价人数 |
| `GET /metadata/tmdb/movie/{id}` | TMDB 电影数字 ID | TMDB 电影资料，复用豆瓣的 `data` 字段结构 |
| `GET /metadata/tmdb/tv/{id}` | TMDB 剧集数字 ID | TMDB 剧集资料，复用豆瓣的 `data` 字段结构 |
| `GET /metadata/tmdb/movie/{id}/poster` | TMDB 电影 ID | 经过校验的图片字节 |
| `GET /metadata/tmdb/tv/{id}/poster` | TMDB 剧集 ID | 经过校验的图片字节 |
| `GET /metadata/ratings/imdb/{imdbId}` | `tt` 开头的 IMDb ID | IMDb 10 分制评分与投票人数 |
| `GET /metadata/ratings/rt?path=...` | 已人工核对的 `m/...` 或 `tv/...` 路径 | 烂番茄影评人百分比、人数及独立均分 |

不接受调用方传入任意网址，也不按片名猜测 IMDb ID 或烂番茄路径。豆瓣详情中能可靠读到的 IMDb ID 可以作为候选标识返回；跨站身份核对仍由影视站负责。首批不做聚合评分、烂番茄观众评分、评论、剧照或播放资源。

海报不嵌入 JSON。豆瓣资料返回来源海报地址；为了让影视站实际取得并处理海报，还需要独立的受控图片读取能力，例如 `GET /metadata/douban/{subjectId}/poster` 返回经过来源与大小校验的图片字节。只返回一个影视站无法读取的上游图片地址，不能视为海报获取成功。

## 豆瓣基础资料

成功响应应包含以下字段。单值未知用 `null`，列表缺失用 `[]`；不使用“未知”“待定”或 `0` 凑齐资料。列表保持来源顺序，不只截取页面默认可见的演员或别名。纯文本字段移除 HTML 标签和脚本，但保留简介的段落内容。

| 字段 | 类型 | 要求 |
| --- | --- | --- |
| `sourceId`, `sourceUrl`, `fetchedAt` | string | 精确 subject ID、对应详情地址、最近成功获取的 UTC RFC3339 时间 |
| `title`, `originalTitle` | string / null | 中文或主片名与原名分开；原名不存在时为 `null` |
| `sourceType` | string / null | 来源可核实的电影／剧集类型；不能直接当作本站“电影／剧集／动漫”分类 |
| `year` | integer / null | 来源可核实的年份；只有年份时不编造月日 |
| `posterSourceUrl`, `summary` | string / null | 海报来源地址、完整简介；图片是否可读取需另行验证 |
| `directors`, `writers`, `actors` | string[] | 完整名单及来源顺序，包含基础资料区折叠的主演 |
| `genres`, `regions`, `languages`, `aliases` | string[] | 保留全部值与顺序；不把豆瓣类型直接当本站“电影／剧集／动漫”分类 |
| `releaseDates` | object[] | 每项 `{ "date": "YYYY-MM-DD", "region": "地区" }`；多条上映／首播日期均保留 |
| `episodeCount` | integer / null | 来源总集数，与本站已采集的播放选集数分开 |
| `runtime` | object / null | `{ "kind": "film" | "episode", "text": "来源片长" }`；区分电影片长与单集片长 |
| `imdbId` | string / null | 来源明确给出的 `tt...` 编号；不根据片名自动猜测 |

示意响应（字段值仅说明格式，不是实时来源快照）：

```json
{
  "source": "douban",
  "sourceId": "37218278",
  "sourceUrl": "https://movie.douban.com/subject/37218278/",
  "status": "ok",
  "fetchedAt": "2026-10-19T04:00:00Z",
  "data": {
    "title": "翠鸟谋杀案",
    "originalTitle": "Marble Hall Murders",
    "sourceType": "TVSeries",
    "year": 2026,
    "posterSourceUrl": "https://example.invalid/poster.jpg",
    "summary": "示例简介",
    "directors": ["示例导演"],
    "writers": ["示例编剧"],
    "actors": ["示例演员甲", "示例演员乙"],
    "genres": ["剧情", "悬疑"],
    "regions": ["英国"],
    "languages": ["英语"],
    "aliases": [],
    "releaseDates": [{ "date": "2026-09-06", "region": "美国" }],
    "episodeCount": 6,
    "runtime": { "kind": "episode", "text": "52分钟" },
    "imdbId": "tt35617054"
  }
}
```

影视站自动发布还要求片名、本站分类、年份、海报、简介、导演、主演、地区、语言在适用时齐全，并会验证海报可用性。**dapi-go 只返回来源事实，不决定能否发布，也不填补缺失值。** 编剧、完整演员、别名、多条日期、集数等仍属采集范围，不能因为不是全部发布必填项就省略。

## TMDB 资料映射与调用约定

TMDB 的成功响应与上述豆瓣详情共用外层字段及完整 `data` 字段集合，未知单值为 `null`，未知列表为 `[]`。`source` 为 `tmdb`，`sourceId` 如 `movie/278`、`tv/1399`，`sourceUrl` 如 `https://www.themoviedb.org/movie/278`。接入时须保留 `sourceId` 中的类型，不能只用数字作为唯一键。`sourceType` 为 `Movie` / `TVSeries`，不推断本站动漫分类。

- 使用 TMDB 官方 v3 API，一次详情请求合并附属资源；语言为 `zh-CN`，中文标题缺失时使用同来源原名，不跨来源补齐。
- 电影从 `credits`、剧集从 `aggregate_credits` 取演职员，保留全剧名单；仅以实际 `Director` 职务判断导演，不把 `created_by` 当导演。编剧取 Writing 部门及 Writer / Screenplay / Story / Teleplay 职务。
- 别名保留来源返回的全部条目。`regions` 使用制作国家名称，剧集缺失制作国家时使用 `origin_country` 国家码；`languages` 使用来源语言名称。没有自行翻译国家、语言或人名。
- 电影保留 `release_dates` 的多地区日期（包括首映、院线及数字发行等来源类型，同日期与地区去重）；地区使用 ISO 国家码。主日期未包含在列表中时另以 `region: null` 保留。剧集只返回已知首播日期，不将制作国家当作播出地区。
- 电影片长取 `runtime`；剧集片长仅取 `episode_run_time`，缺失则为 `null`。`episodeCount` 为来源总集数。IMDb ID 取来源明确给出的编号。
- 海报使用 TMDB 官方图片源 `w500` 尺寸，独立海报路由返回图片字节。TMDB Key 不会随图片请求发送。
- TMDB 不返回 `rating`；未实现搜索、自动匹配、季／单集详情或豆瓣失败自动回退。

配置 `METADATA_API_KEY`（至少 16 字符，用于 moonshot-tv 调用本服务）及 `TMDB_API_KEY`（仅本服务使用的上游 v3 Key）。请求使用 `Authorization: Bearer <METADATA_API_KEY>`，配置全局 `API_PROXY_KEY` 时还须 `X-Api-Key`。调用方无需持有 TMDB Key，不允许传任意 URL 或查询参数。

HTTP 状态：参数错误 400，网关鉴权失败 401，确认 TMDB 条目不存在 404，上游或解析错误 502；TMDB Key 未配置、上游限流或冷却期间为 503。限流时附带剩余 `Retry-After` 秒数；豆瓣 HTTP 400 / `subject_ip_rate_limit` 识别为限流并冷却十分钟。只有官方 API 同时返回 HTTP 404、`success: false` 和错误码 34 才认定 TMDB `not_found`；海报 404 不代表条目不存在。

## 三站评分

评分单独返回，允许只刷新评分而不重采整部影片资料。统一字段如下：

```json
{
  "source": "rt",
  "sourceId": "tv/marble_hall_murders/s01",
  "sourceUrl": "https://www.rottentomatoes.com/tv/marble_hall_murders/s01",
  "status": "ok",
  "fetchedAt": "2026-10-19T04:00:00Z",
  "rating": { "score": 75, "scale": 100, "votes": 8, "average": 7.2, "averageScale": 10 }
}
```

| 来源 | `score` / `scale` | `votes` | `average` / `averageScale` |
| --- | --- | --- | --- |
| 豆瓣 | 豆瓣分数 / 10 | 评价人数 | `null` / `null` |
| IMDb | IMDb 分数 / 10 | 投票人数 | `null` / `null` |
| 烂番茄 | 影评人新鲜度百分比 / 100 | 影评人数 | 独立影评人均分 / 10；来源未提供时为 `null` |

烂番茄的百分比与均分是两个不同指标，不互相换算；本阶段不返回观众评分。IMDb 优先使用可用的官方评分数据文件，不能把豆瓣页上提供的 IMDb 编号当作 IMDb 评分。未评分时 `status` 为 `unrated`，分数、人数和均分均为 `null`，不能写成 0。

### IMDb 文件来源与缓存

`GET /metadata/ratings/imdb/{imdbId}` 输入完整的规范 IMDb ID，例如 `tt0111161`；不接受调用方 URL 或查询参数。使用官方 `title.ratings.tsv.gz`，不抓 IMDb 标题页，也不需要上游 API Key。`sourceUrl` 仍为可点击的作品页；响应额外包含：

```json
{
  "dataset": {
    "url": "https://datasets.imdbws.com/title.ratings.tsv.gz",
    "lastModified": "2026-10-19T00:49:11Z",
    "runDate": "2026-10-18"
  }
}
```

这是字段示意。`lastModified`、`runDate` 直接读取来源响应头，缺失为 `null`；不能将来源批次时间改成当前时间。`fetchedAt` 是该批文件成功下载及校验的 UTC 时间。同一批数据的所有编号共享该时间，后续查询 `cached: true`，不会伪造每条评分的独立抓取时间。

首次查询下载、解压、完整验证 TSV 和 gzip 校验和，再一次性发布只读内存索引；同批并发请求只加载一次。24 小时后由下次请求刷新；服务重启后重新下载，无后台定时任务或磁盘缓存。限制压缩正文 32 MiB、解压正文 256 MiB，拒绝坏表头、坏记录、重复编号及不完整下载。加载失败至少一分钟后重试；429 另按 `Retry-After` 独立冷却。过期刷新失败返回本次失败，不能用旧索引生成新的成功。

未包含编号时，HTTP 200 / `status: not_in_dataset`，`rating.score`、`votes`、`average`、`averageScale` 均为 `null`；这不是 `unrated` 或 `not_found`。公开数据文件限个人、非商业使用，许可说明见 [IMDb 官方文档](https://data.imdb.com/non-commercial-datasets/)。

### 烂番茄作品身份与评分

`GET /metadata/ratings/rt?path=...` 只接收一个 `path` 参数，格式为 `m/作品`、`tv/作品` 或 `tv/作品/s01`；作品部分仅含小写字母、数字与下划线。拒绝完整 URL、穿越路径、重复或额外参数。剧集整剧页和各季评分独立，不自动互相替代。

普通 HTTP 只请求固定官方域名，读取 `media-scorecard-json` 中的 `criticsScore.score`、`reviewCount`、`averageRating`，不读取观众评分或 Top Critics 冒充全体影评人。核对 canonical、JSON-LD 的完整作品／季地址、类型和标题；若存在明确标记为 Tomatometer 的 JSON-LD 聚合评分，再核对百分比、人数与量表。一旦冲突就失败，不挑一个值继续返回。

百分比 `scale: 100`，独立均分仅在来源提供时返回 `average` 和 `averageScale: 10`；百分比为 0 且确有评价时仍是有效的 `ok`。只有确认对应作品存在、影评人评分块存在、评分与均分缺失且评价人数为 0 时返回 `unrated`，对外分数、人数和均分均为 `null`。

上游 403、404、验证页、缺少评分块或字段冲突不会当作 `unrated` 或 `not_found`。重定向不自动跟随，调用方须提供已核对的规范路径。成功与未评分结果缓存一分钟，过期刷新失败返回本次失败；429 返回 HTTP 503 与 `Retry-After`，来源间冷却互不影响。

## 来源状态与失败语义

每次结果保留 `source`、`sourceId`、`sourceUrl`、`status`；成功或确认未评分时提供 `fetchedAt`。失败时提供 `attemptedAt`、稳定的错误码和不含凭证的简短说明。豆瓣 H5 补充页跳转至安全检查页时，Frodo 主资料与演职员已核实即可返回 `status: ok`、`partial: true`；编剧、IMDb 编号及补充页独有的日期不伪造，调用方保留已有完整字段，后续重新采集。`partial` 缺省表示此次没有该限制。建议状态：

| `status` | 含义 | 影视站处理 |
| --- | --- | --- |
| `ok` | 验证为所请求条目且解析成功 | 保存本次快照 |
| `unrated` | 已确认对应条目存在，来源明确尚无评分 | 记录未评分，不生成零分 |
| `not_in_dataset` | IMDb 官方评分文件暂未包含此编号，不能判断作品是否存在或已评分 | 保留已有值，等待后续数据文件 |
| `not_found` | 已可靠确认指定来源**整部条目**不存在 | 仅豆瓣基础资料的此状态可进入 TMDB 选源判断 |
| `fetch_failed` | 超时、限流、验证页、拒绝访问或网络错误 | 保留上次成功值并重试，不推断未收录 |
| `parse_failed` | 返回页面存在但结构变化或所需值不能可靠解析 | 保留上次成功值，记录待修复 |
| `identity_mismatch` | 跳转到别的作品、编号或季不一致 | 不写入，交人工核对 |

IMDb `sourceUrl` 可指向供用户点击的对应标题页，但服务端须记录实际数据来自官方评分文件；不能把标题页说成评分抓取来源。上游 HTTP 404、空页面或验证页不能单独证明豆瓣整部未收录。失败时不能把旧快照伪装成新的 `ok`，不能清空影视站已有的成功评分。例如：

```json
{
  "source": "douban",
  "sourceId": "37218278",
  "sourceUrl": "https://movie.douban.com/subject/37218278/",
  "status": "fetch_failed",
  "attemptedAt": "2026-10-19T04:00:00Z",
  "error": { "code": "upstream_unavailable", "message": "来源未返回可用的影片资料" }
}
```

## 获取与验收边界

- 只允许预定来源域名和经过校验的 ID／路径；不记录或回传 Cookie、API 密钥、账号密码、整页 HTML。接口应沿用 dapi-go 的服务端鉴权，不能让浏览器直接调用私密上游。
- 普通 HTTP 请求可以作为首选，但必须确认确实拿到目标作品正文及编号；HTTP 200 的验证页不是成功。记录本次使用的获取方式和上游状态用于排查，具体字段可留在服务端日志。
- 先用豆瓣 `37218278`、其他电影／剧集／动漫样本，以及未评分、明确未收录、拒绝访问、页面变化、海报不可读的样本验收。重点核对完整主演、别名、多日期、评分人数和海报实际可读性；数值按测试时来源核对，不固定为本文件示例。
- 影视站已确认评分刷新规则为近期／连载每日、稳定历史每周。调用时机与发布审核仍由影视站管理；dapi-go 可以缓存来源结果，但须返回真实最近成功时间，并让调用方分辨缓存与本次获取失败。
