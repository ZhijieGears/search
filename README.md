# search

- 契约：[`contract/openapi.yaml`](contract/openapi.yaml)；清单：[`gear.yaml`](gear.yaml)。改了契约后跑 `go generate ./gen/...`，再 `go mod tidy`：骨架没有操作，`gen/` 不引用 `github.com/go-faster/errors` 与 `github.com/go-faster/jx`，它们在 `go.mod` 里是 `// indirect`；第一个操作生成后 `gen/` 直接引用它们，`go mod tidy` 把它们改成直接依赖，不提交这一步 gearcheck 的整洁检查就失败。
- 各语言的实现都要通过的用例：`tests/cases/<操作>.json`，一个操作一个文件（`operation`、`cases`）。每个用例是一批里的一项：`params` 是整批共用的参数，`gear_test.go` 的 `batch` 写明哪几个字段组成请求里的一项（`a_text:a` 把用例的 `a_text` 放进那一项的 `a`，用例里没有的字段不放进那一项；只写一个不带 `:` 的字段时，那一项就是这个字段的值本身），其余字段是这一项的结果；`batch` 的字段为空时，用例的 `request` 是整个请求，其余字段是整个响应。`note` 是用例的说明，不参与比较。用例里的数读成 `json.Number`，保留原文（`1.10` 不变成 `1.1`）原样发出；结果与用例按数值精确比、不按写法（`1.1` 等于 `1.10`，超出 float64 精度的整数也分得开）；结果只能近似时（浮点计算、迭代求解），期望的对象里写 `tolerance`（相对容差，一个数），这个对象自己那一层两边都是数的字段（JSON 数，或两边都是写成数的字符串）在 |实际−期望| ≤ 容差×|期望| 时算相等，嵌套的对象照样精确比，结果里出现 `tolerance` 算不等——读与比只在 `internal/casejson`，`gear_test.go` 与 `bench/` 都用它。同一组 `params` 的用例合成一批发出，超过契约里那个字段的 `maxItems` 时分成几批。
- Go：`github.com/ZhijieGears/search`；`search.New(数据目录, 配置)` 实现生成的 `gen.Handler`，`Open`、`Handler`、`Manifest` 与 `New` 的签名每个 Gear 都一样（没有数据的也收数据目录、不用它；gearcheck 核对），launchpad 在进程内直接调，远程调用用 `gen.Client`，签名相同。操作的错误响应引用契约里的 `#/components/responses/Problem`，`Gear.NewError` 用 `gearkit.ProblemFor` 填它。
- 单独运行：`gear-search serve --socket PATH` 或 `--port N`，有数据时加 `--data DIR`，有模型时加 `--models DIR`，配置用 `--config FILE`；`/healthz`、`/manifest` 与 `Gear-Timeout` 头来自 [gearkit](https://github.com/ZhijieGears/gearkit)。
- 每个期望值写明出处（launchpad `gears/README.md` 2.4 节）：每个用例的 `source` 是外部出处的网址（`https://…`：法规或官方的例题、官方计算器的输出、标准的测试向量），或 `reference`（`tests/make/` 的参照实现算出、或 `tests/sources/` 下存的参照输出，两者至少有一个）；实现回显的字段（例如所用规则的版本）列在文件的 `echo` 里，不参与比较；结果里嵌套的字段写成路径（`symbols.position`，经过列表时对每一项）。`TestCaseSources` 查每个用例都写了。
- 要靠构建标签才编进来的部分（默认不该编进来的：要专利许可的编解码，例如 image 的 `heic`；要 C 库的）：标签写进 `gear.yaml` 的 `build_tags`。用例里写 `without: {<标签>: {<字段>: <没编进它时的期望值>, …}}`，值为 `null` 的字段那时不出现；带这个标签编译的测试文件里写 `func init() { casejson.Built["<标签>"] = true }`。`gear_test.go` 与 `bench/cases` 读用例时按这次编进了哪些换上对应的期望值。gearcheck 核对代码里用到的标签（`//go:build` 与 `casejson.Built` 的键）正是 `build_tags` 声明的，并对每个标签多跑一轮 lint 与测试（devkit 的 README），Gear 自己不写再跑一遍测试的代码；标签要 C 库时，`ci.yml` 给 `go-gear.yml` 加 `apt-packages: <Ubuntu 包名>`。
- `tests/make/`：程序生成的用例的生成器与参照实现，一个 Go 的 `main` 包：`go run ./tests/make <目录>` 把它生成的文件按在 `tests/` 下的相对路径（`cases/<操作>.json`、`sources/…`）写进那个目录；`TestGeneratedCasesAreCurrent` 重新生成、逐字节比提交的文件，CI 里随测试一起跑；它不能导入被测的实现（模块里只许 `internal/casejson`），否则写进去的是实现回显。改了生成器后跑 `go run ./tests/make tests` 再提交。没有 `tests/make/` 时这项不跑。
- 加载单位（数据包、原始文件、模型与从代码或数据建出来的东西）在 `New` 里登记进 `gearkit.Units`，默认启动时加载，配置的 `lazy` 改成第一次用到时（只由项目选）。测试在启动时加载的方式下跑全部用例；懒加载只验证两件事（launchpad `gears/README.md` 2.5 节）：`gear_test.go` 的 `unitCase` 给每个单位指定一条用到它的用例（文件与 `note`），`TestLazyUnitsLoadOnFirstUse` 在全懒的 Gear 上跑它，再让 8 个请求同时第一次用到它；CI 带 `-race`（`ci.yml` 的 `race: true`）。数据包与原始文件的构建程序在 `data/`：`go run ./data/build`（用法见 gearkit 的 README）。
- 有状态的用例：`fixture` 是许多用例共用、谁也不改的库（`tests/fixtures/<名字>.json` 的 `steps`），`given` 是这一个用例先做的几步；`casejson.Setup` 做它们，`request` 再发出。索引的名字由用例自己起，互不相撞，全部用例在一个库里跑。
- 要存数据的 Gear（launchpad `gears/README.md` 2.2 节；接口见 gearkit 的 README“存的数据”）加这几处，不存的不写：`gear.yaml` 的 `database: {postgres: 16, extensions: […]}`；`migrations/` 下的 SQL 文件，`gear.go` 用 `//go:embed migrations/*.sql` 导出 `var Migrations embed.FS`，`New` 用 `database.Open` 打开 `Config.Database`；`cmd/gear-search/main.go` 的 `gearkit.Gear` 加 `Databases`；`gear_test.go` 的每个 Gear 用 `dbtest.New` 给自己的库，`bench/load` 与 `bench/` 里的程序用 `dbtest.Create`。
- 测试用发布了的数据包，不在每次运行时重建数据或重新生成表：要从代码或来源建出来的，缓存在临时目录之外、以输入的哈希为键；生成的文件是不是最新的，只在 `TestGeneratedCasesAreCurrent` 里比一次（calendar 的整套测试由此从 28.9 s 降到 1.8 s）。
- 比较分配次数的测试在 `-race` 下数不准（竞态检测时 `sync.Pool` 随机丢掉放回的对象）：这项比较放进一对文件，`//go:build !race` 的那份比，`//go:build race` 的那份只跳过这一项，其余照常跑。

功能目录分给这个 Gear 的功能：

- 多语言全文检索：按语言分词、高亮、分面
- 向量近邻检索
- 全文加向量的混合检索
- 自动补全与联想

每个功能做到了哪一步、依据哪些标准与论文、五类候选找到了什么、比过哪些、选了哪个：[`candidates.yaml`](candidates.yaml)（写法见 devkit 的 README）。

## 做什么

只检索调用方交给它的文档。一个库里可以有许多互不相干的索引，每个在建立时定下语言、文本字段、过滤字段与向量（模型、维度、距离）。

| 操作 | 做什么 |
| --- | --- |
| `createIndex`、`listIndexes`、`dropIndex` | 建、看、删索引 |
| `putDocuments`、`putVectors` | 放入或替换文档（文本、过滤字段的值、向量、补全项、引用）；给已有的文档补向量。同样的文档再放一次什么都不变 |
| `deleteDocuments`、`listDocuments` | 按键或按引用（一个文件、一个人）删；列出键，用来和来源核对、找缺向量的文档 |
| `startRebuild`、`advanceRebuild`、`switchIndex`、`cancelRebuild` | 换语言、字段或嵌入模型：在旁边重建，边建边照常检索与写入，建好再换过去 |
| `searchText` | 全文检索：任一词或全部词、短语、排除、词首、错字、字段加权，带总数、分面、高亮、分页 |
| `searchVectors` | 向量近邻：图或逐个比较，回答说明是哪一种 |
| `searchHybrid` | 两者融合：按名次（默认）或按分数 |
| `complete` | 边输入边补全，中文可打拼音与首字母 |

- **权限**：每个检索都必须带 `filter`（字段上的条件，可用与、或、非组合，一次最多 5 万个值），漏了就是错误；放行全部要明写 `{"all": []}`。回答与“一个只有看得见的文档的索引”给的完全一样：总数、分面、高亮、补全，连分数用的词频都只来自看得见的文档，所以从分数也推不出隐藏的文档。索引里存文档的属性（属于哪个部门、谁能看），由调用方按用户算出条件。
- **可能存了个人信息**：文档带 `references`，launchpad 按单据或按人删除时用 `deleteDocuments` 的 `references`；删后各张表里什么都不留（`TestDeletingAPersonLeavesNothingBehind` 逐表查过），替换文档时旧的词也一起走。数据库自己的空闲页要等 VACUUM，与 launchpad 的表一样。
- **向量由调用方给**，带上嵌入模型与版本的名字；查询的向量与索引的模型不同是错误，不会混着比。
- **不做的**：推荐、重排序（textpair）、分块（chunk）、同义词改写（lexical）、平台自己单据的检索；停用词表（BM25 自己压低常见词）；德语合成词的拆分；拼音全拼与首字母混打（`bjdaxue`）；按文档合并同一文件的几块。

## 怎样做的

- **表**：每个索引的每一次建立（generation）有自己的一组表 `doc_<n>`、`word_<n>`、`body_<n>`、`completion_<n>`、`vector_<n>`（[`migrations/00001_indexes.sql`](migrations/00001_indexes.sql)）。各索引的维度、距离、统计互不影响，换过去是改一行，旧的整组表直接删掉，不留碎片。
  - 运行的角色只能读写行，不能建表，所以建表、清 GIN 的待合并列表与删表由迁移建的三个 `SECURITY DEFINER` 函数做；它们只收数字与一个固定的词，`search_path` 写死，schema 只有这个 Gear 的角色能用。
- **词**：以空格分词的文字按 UAX #29 切词，归一（NFKC、大小写、重音），19 种语言再取 Snowball 词干；中、日、韩、泰、老挝、高棉、缅甸文每两个相邻的字成一对，中文先转简体。词的语言看文档的 `language` 与索引的 `languages`。
- **排序**：一个 `tsvector` 列的 GIN 索引，每个词在每个字段一项，词频每到 2、3…8、10、12、16、24、32、64、128 多一项；查询用它数出每篇每个词的次数，和过滤出的文档连接后算 BM25F。两样只在找到的前 1000 篇里加分，不单独找文档：汉字、假名、谚文的单字；`match: any` 时常见的词（超过看得见的 1/5 且超过 1000 篇都有，查询里另有少见的词）。用自然语言提的问题里总有“是”“the”这样的词，让它们各自去找，一次查询的大半时间都花在上面，总数与分面也没有意义。
- **写入**：一个请求一个事务，先分析、后上锁；一批新词先进 GIN 的待合并列表，提交前清空（1000 篇一批时比逐个插快约 4 倍，2026-12-14 在 4.3 万篇上试的）。同一篇文档的写入按键的次序上锁；重建时每次写入两边都写。
- **以后改表**：表是运行时建的，迁移要对 `generation` 里的每一行改一遍（`DO` 循环），并改 `make_generation`。
- **换分析**：分析的写法有版本号，存在索引里；新版本的 Gear 改了它，旧索引照样能用、`outdated` 为真，`startRebuild` 重建（文档的原文都在，不用调用方重发；只有换嵌入模型要重发向量）。
- **lexical**：只用它的繁转简与拼音（数据包 `opencc`、`pinyin`），只有 `languages` 里有中文时才调；它别的加载单位用配置 `needs.lexical.lazy` 留到第一次用（例如 `["jieba-*", "ipadic-*", "lingua", "collation", "dates"]`），省下常驻内存。

## 相关性

RELEVANCE

## 候选与选择

用 devkit 的 `gearbench` 量（用法与 `bench/` 的约定见 devkit 的 README），原始输出在 `bench/results/`；报“可以测了”之前跑 `gearbench -check <部分名>…`。`bench/` 的分工：

- `bench/cases`：每个部分的用例，`Sources[<部分名>] = cases.Source{…}`：`File` 是 `tests/cases/` 下的文件，`Select` 从中挑；要靠程序生成的（太大不便提交，或由参数造出来）写 `Generate`，接在选出的之后，只用生成的时不写 `File`。
- `bench/adapt/<候选>`：每个候选怎样调，`Prepare(用例) 输入` 与 `Run(输入) 结果`。把用例变成候选要的输入（编码、组请求、建对象）都放在 `Prepare` 里：每个用例只做一次、在计时之外，计时的只有 `Run`；不要在 `Run` 里再按用例内容找缓存。
- `bench/compare/parts.go`：每个部分的 `Part`，列出候选（`Name`、`Footprint`、它的 `Prepare` 与 `Run`；没通过适配、不计时的候选不写 `Footprint`，只跑正确性测试，`bench/list` 照样列出它、程序名留空）；结果不能按 JSON 原样比的（像素、有损编码）写 `Check`，代替原样比较。
- `bench/footprint/<程序>/main.go`：只有一行 `measure.Run(<部分名>, <候选>.Prepare, <候选>.Run)`，`baseline` 是 `measure.Run("", nil, nil)`；经 cgo 在 C 的堆上分配的候选用 `cheap.RunC`（`bench/footprint/measure/cheap`，把 glibc `mallinfo2` 量到的 C 堆的增长加进读数，只有它要 C 编译器；没有这种候选的 Gear 删掉 `cheap/`，别的不用改）。`measure` 带着每个程序共有的部分（Gear 的 `gen`、读用例），所以 `baseline` 不会比候选重；测试守着每个程序都从 `measure` 起。
- `bench/load`：量加载（`gearbench -load`）：装上已发布的数据包，项目提供的表（`gear.yaml` 的 `provided`）从 `tests/data/<表>.csv` 的样例行建出来。
- 别的语言按原生方式量的候选列在 `bench/native.yaml`。

## 版本

Go 1.27.5。

## 许可证

Apache-2.0。
