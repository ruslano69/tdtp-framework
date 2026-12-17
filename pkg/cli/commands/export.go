package commands

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/adapters/base"
	"github.com/ruslano69/tdtp-framework/pkg/adapters/mssql"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/mercury"
	"github.com/ruslano69/tdtp-framework/pkg/processors"
	"github.com/ruslano69/tdtp-framework/pkg/storage"
	"github.com/ruslano69/tdtp-framework/pkg/transform"
)

// ExportOptions holds options for export operations
type ExportOptions struct {
	TableName        string
	OutputFile       string
	Query            *packet.Query
	Fields           []string // Column projection: nil/empty = all columns
	ProcessorMgr     ProcessorManager
	Compress         bool
	CompressLevel    int
	CompressAlgo     string // Алгоритм сжатия: "zstd" (по умолчанию) или "kanzi"
	EnableChecksum   bool   // Add XXH3 checksum for data integrity verification
	ReadOnlyFields   bool   // Include read-only fields (timestamp, computed, identity)
	Fast             bool   // Skip SpecialValues detection for maximum export speed
	ColumnDelta      bool   // Opt-in experimental delta transform for compressed columns
	Columnar         bool   // Write Data column-major (layout="columns")
	Stream           bool   // Потоковый экспорт (см. streamExportTable)
	PacketSizeMB     int    // --packet-size: размер одной части в МБ (0 = умолчание ~1.9 МБ)
	FallbackRowLimit int64  // Max rows for in-memory fallback when SQL pushdown fails (0 = unlimited)

	// v1.3.1 compact format
	Compact     bool     // Enable compact format output
	FixedFields []string // Explicit fixed field names; nil = auto-detect from _prefix
	CompactTail bool     // Write tail row with all fixed fields explicit

	// v1.4 integrity — xxh3_128 hashes (Schema + Data + Packet fingerprint).
	// Computed BEFORE compression so hashes cover plain-text rows.
	// Consumer must decompress first, then call pipeline.VerifyAndPrepare.
	IntegrityV14  bool   // Stamp packet with v1.4 xxh3_128 hashes
	MercuryURL    string // Optional: register hash in xzMercury (empty = local integrity only)
	MercuryCaller string // X-Caller header for Mercury registration (default: "tdtpcli")

	// Encryption (--enc / --enc13 tier). Requires MercuryURL.
	// Key is bound in xZMercury (burn-on-read).
	//
	// Encrypt=true, EncryptLegacy=false (--enc, default since v1.5):
	//   TDTP v1.5 section-level format — QueryContext/Schema/Data go opaque,
	//   Header stays plain XML. Key bound to pkt.Header.MessageID. Output
	//   stays a normal .tdtp.xml file (still valid XML).
	//   Consumer reads with: --import file.tdtp.xml --mercury-url http://...
	//
	// Encrypt=true, EncryptLegacy=true (--enc13):
	//   Legacy TDTP v1.3 whole-packet binary blob. Output file: <name>.tdtp.enc.
	//   Consumer reads with: --import file.tdtp.enc --mercury-url http://...
	Encrypt       bool // AES-256-GCM via xZMercury BindKey/RetrieveKey
	EncryptLegacy bool // true = --enc13 (whole-blob v1.3); false = --enc (v1.5 section-level, default)

	// Object storage (S3/SeaweedFS). Non-nil → stream to object storage instead of local file.
	StorageCfg *storage.Config // storage driver config with bucket
	StorageKey string          // object key within the bucket
}

// ProcessorManager interface for applying data processors.
// Embeds processors.PacketProcessor so it can participate in PacketChain directly.
type ProcessorManager interface {
	processors.PacketProcessor // Name() + ProcessPacket()
	HasProcessors() bool
}

// compactProc адаптирует applyCompactToPacket в PacketProcessor.
type compactProc struct {
	fixedNames []string
	writeTail  bool
	warnings   compactWarnings // one warning per field, not per part
}

func (p *compactProc) Name() string { return "compact" }
func (p *compactProc) ProcessPacket(_ context.Context, pkt *packet.DataPacket) error {
	return applyCompactToPacket(pkt, p.fixedNames, p.writeTail, &p.warnings)
}

// compressProc адаптирует compressPacketData в PacketProcessor.
type compressProc struct {
	algo     string
	level    int
	checksum bool
	columnar bool
	delta    bool
}

func (p *compressProc) Name() string { return "compress" }
func (p *compressProc) ProcessPacket(_ context.Context, pkt *packet.DataPacket) error {
	return compressPacketDataWithDelta(pkt, p.level, p.algo, p.checksum, p.columnar, p.delta)
}

// integrityProc computes TDTP v1.4 xxh3_128 integrity hashes and optionally
// registers the packet fingerprint in xzMercury as the authoritative hash record.
//
// MUST run BEFORE compressProc — hashes cover plain-text rows.
// The compressed packet carries the integrity attributes intact; the consumer
// decompresses first, then calls pipeline.VerifyAndPrepare to verify.
type integrityProc struct {
	mercuryClient *mercury.Client // nil = local integrity only (no Mercury registration)
	mercuryURL    string          // embedded in Dictionary as @MRC for consumer pre-flight
	caller        string
}

// columnarProc — колоночная раскладка как шаг цепочки.
//
// Раньше её не было: раскладка применялась писателем (materializeForWrite) и
// полем внутри compressProc. Обычный экспорт проходил через писателя и потому
// работал, а потоковый пишет части сам, минуя генератор с флагом, — и
// --stream --columnar без сжатия молча не делал ничего. Со сжатием делал,
// потому что до него дотягивался compressProc.
//
// Теперь это шаг, и порядок ему задаёт реестр pkg/transform: после integrity,
// до compress. EnsureColumnar идемпотентна, так что повторный вызов из
// compressProc безвреден.
type columnarProc struct{}

func (p *columnarProc) Name() string { return "columnar" }

func (p *columnarProc) ProcessPacket(_ context.Context, pkt *packet.DataPacket) error {
	packet.EnsureColumnar(pkt)
	return nil
}

// encryptProc — v1.5 посекционное шифрование как шаг цепочки.
//
// Только v1.5. Legacy --enc13 шагом быть не может: он подменяет сериализацию
// целиком, отдавая двоичный блоб вместо XML, то есть это формат контейнера, а
// не преобразование пакета. Он и остаётся в writePacket, и в реестре
// pkg/transform его нет — объявить там то, что не встраивается в цепочку,
// значило бы соврать о нём проверке совместимости.
type encryptProc struct {
	mercuryURL string
	uuids      *[]string // куда сложить UUID пакетов — их печатают пользователю
}

func (p *encryptProc) Name() string { return "encrypt" }

func (p *encryptProc) ProcessPacket(ctx context.Context, pkt *packet.DataPacket) error {
	uuid, err := EncryptSectionsInPlace(ctx, pkt, p.mercuryURL, pkt.Header.TableName)
	if err != nil {
		return err
	}
	if p.uuids != nil {
		*p.uuids = append(*p.uuids, uuid)
	}
	return nil
}

func (p *integrityProc) Name() string { return "integrity" }

func (p *integrityProc) ProcessPacket(ctx context.Context, pkt *packet.DataPacket) error {
	// Integrity stamping is a v1.4 feature — upgrade packet version so the consumer
	// pipeline (VerifyAndPrepare) recognises this packet as v1.4 and runs the
	// 3-step pre-flight (Mercury → local xxh3 → Dictionary expansion).
	// Without this, consumer treats packet as pre-v1.4 and skips all integrity checks.
	// BumpVersion, not assignment: the packet may already carry a higher stamp.
	packet.BumpVersion(pkt, "1.4")

	// Embed Mercury base URL in Dictionary as @MRC so the consumer knows
	// where to call GET /api/hashes/{uuid}/{part}?xxh3=... for pre-flight.
	// Only added when Mercury registration is active — no URL = no entry.
	//
	// MUST run before ComputeIntegrity below, not after: this mutates
	// Schema.Dictionary, which is part of what Schema.XXH3 hashes. Adding
	// it afterward (an earlier version of this function did) stamps a hash
	// over content that's about to change, so the consumer's recomputed
	// hash — over the packet's real, final Dictionary — would never match
	// what was registered. Found live: any --integrity --mercury-url
	// export failed VerifyIntegrity on import with a schema hash mismatch,
	// 100% reproducible, not a corner case.
	if p.mercuryClient != nil && p.mercuryURL != "" {
		if pkt.Schema.Dictionary == nil {
			pkt.Schema.Dictionary = &packet.Dictionary{}
		}
		// Avoid duplicate @MRC if packet already carries one (e.g. from data export).
		hasMRC := false
		for _, e := range pkt.Schema.Dictionary.Entries {
			if e.Short == "@MRC" {
				hasMRC = true
				break
			}
		}
		if !hasMRC {
			pkt.Schema.Dictionary.Entries = append(pkt.Schema.Dictionary.Entries,
				packet.DictEntry{Short: "@MRC", Full: p.mercuryURL},
			)
		}
	}

	if _, err := packet.ComputeIntegrity(pkt); err != nil {
		return fmt.Errorf("integrity: %w", err)
	}
	// Print abbreviated fingerprints (first 8 hex chars = 32 bits) for operator visibility.
	schemaShort, dataShort, pktShort := pkt.Schema.XXH3, pkt.Data.XXH3, pkt.XXH3
	if len(schemaShort) > 8 {
		schemaShort = schemaShort[:8]
	}
	if len(dataShort) > 8 {
		dataShort = dataShort[:8]
	}
	if len(pktShort) > 8 {
		pktShort = pktShort[:8]
	}
	fmt.Printf("  → Integrity: schema=%s… data=%s… packet=%s…\n", schemaShort, dataShort, pktShort)

	if p.mercuryClient == nil {
		return nil
	}

	caller := p.caller
	if caller == "" {
		caller = "tdtpcli"
	}
	if err := p.mercuryClient.RegisterHash(ctx,
		pkt.Header.MessageID, pkt.Header.PartNumber,
		pkt.XXH3, pkt.Header.TableName, caller, pkt.Version,
	); err != nil {
		return fmt.Errorf("mercury RegisterHash: %w", err)
	}
	fmt.Printf("  → Registered in Mercury: uuid=%s part=%d\n",
		pkt.Header.MessageID, pkt.Header.PartNumber)
	return nil
}

// ExportTable exports a table to TDTP XML file
func ExportTable(ctx context.Context, config *adapters.Config, opts ExportOptions) error {
	if opts.ColumnDelta && (!opts.Columnar || !opts.Compress) {
		return fmt.Errorf("--column-delta requires --columnar and compression")
	}
	if opts.ColumnDelta && opts.CompressAlgo != "" && opts.CompressAlgo != processors.AlgoZstd && opts.CompressAlgo != processors.AlgoKanzi {
		return fmt.Errorf("--column-delta requires zstd or kanzi")
	}
	// Create adapter
	adapter, err := adapters.New(ctx, *config)
	if err != nil {
		return fmt.Errorf("failed to create adapter: %w", err)
	}
	defer func() { _ = adapter.Close(ctx) }()
	defer reportParseFailures(os.Stderr, adapter)

	fmt.Printf("Exporting table '%s'...\n", opts.TableName)

	// Add includeReadOnly flag to context for MS SQL adapter
	// (other adapters will ignore it)
	ctx = mssql.WithIncludeReadOnlyFields(ctx, opts.ReadOnlyFields)

	// --fast: skip SpecialValues detection for maximum throughput
	if opts.Fast {
		type specialValueSkipper interface{ SetSkipSpecialValues(bool) }
		if sv, ok := adapter.(specialValueSkipper); ok {
			sv.SetSkipSpecialValues(true)
		}
	}

	// --columnar: колоночная раскладка Data. Ставится тем же приёмом, что --fast,
	// потому что адаптеры не имеют общего интерфейса настроек экспорта: у кого
	// метод есть — тому и достаётся.
	if opts.Columnar {
		type columnarSetter interface{ SetColumnarLayout(bool) }
		if cs, ok := adapter.(columnarSetter); ok {
			cs.SetColumnarLayout(true)
		}
	}

	// --packet-size: размер одной части. Тем же приёмом, что --fast и
	// --columnar, но с ОТКАЗОМ вместо тихого пропуска, и это не стилистика.
	//
	// Раньше флаг применялся только в broker.go, и только там, где приведение
	// типа удавалось — то есть на одном MSSQL. Файловый экспорт не применял его
	// никогда. Пользователь просил части по 8 МБ, получал по 1.9 и никакого
	// сообщения: команда завершалась успехом, флаг был принят, не сделано
	// ничего. Ровно та же форма отказа, что у --columnar на пути запросов.
	//
	// Все пять адаптеров метод имеют, так что провал приведения означает новый
	// адаптер, который о размере части не знает. Про это лучше сказать.
	if opts.PacketSizeMB > 0 {
		type packetSizeSetter interface{ SetMaxMessageSize(int) }
		sizer, ok := adapter.(packetSizeSetter)
		if !ok {
			return fmt.Errorf("--packet-size is not supported by the %s adapter", config.Type)
		}
		sizer.SetMaxMessageSize(packet.PacketSizeBudget(opts.PacketSizeMB))
	}

	// --fallback-row-limit: safety-net против обвала на in-memory сканах
	if opts.FallbackRowLimit > 0 {
		type fallbackLimiter interface{ SetMaxFallbackRows(int64) }
		if fl, ok := adapter.(fallbackLimiter); ok {
			fl.SetMaxFallbackRows(opts.FallbackRowLimit)
		}
	}

	// If fields projection is requested, ensure we go through ExportTableWithQuery
	// (even if no other query params are set) so the adapter can build SELECT f1,f2,...
	if len(opts.Fields) > 0 {
		if opts.Query == nil {
			opts.Query = packet.NewQuery()
		}
		opts.Query.Fields = opts.Fields
	}

	// --stream: читаем, пакуем и пишем по частям, не держа таблицу в памяти.
	//
	// Отдельная ветка, а не режим общего кода, потому что различие
	// структурное: обычный путь получает все пакеты и только потом строит
	// цепочку, потоковый строит цепочку заранее и обрабатывает часть сразу.
	// Второго прохода по таблице у него нет.
	if opts.Stream {
		streamer, ok := adapter.(base.StreamingDataReader)
		if !ok {
			return fmt.Errorf("--stream is not supported by this adapter yet (SQLite only for now)")
		}
		if opts.Query != nil {
			return fmt.Errorf("--stream does not support filters yet: run without --where/--limit/--fields")
		}
		schemaReader, ok := adapter.(interface {
			GetTableSchema(context.Context, string) (packet.Schema, error)
		})
		if !ok {
			return fmt.Errorf("--stream: adapter cannot report a table schema")
		}
		schema, schemaErr := schemaReader.GetTableSchema(ctx, opts.TableName)
		if schemaErr != nil {
			return fmt.Errorf("failed to read schema: %w", schemaErr)
		}
		fmt.Fprintf(os.Stderr, "⚠ --stream is BETA: verified on SQLite, MSSQL, MySQL and PostgreSQL\n")
		fmt.Printf("Streaming export of '%s'...\n", opts.TableName)
		return streamExportTable(ctx, streamer, schema, opts.TableName, opts)
	}

	// Export with or without query
	var packets []*packet.DataPacket
	if opts.Query != nil {
		fmt.Printf("Applying filters...\n")
		packets, err = adapter.ExportTableWithQuery(ctx, opts.TableName, opts.Query, "tdtpcli", "")
	} else {
		packets, err = adapter.ExportTable(ctx, opts.TableName)
	}

	if err != nil {
		return fmt.Errorf("export failed: %w", err)
	}

	if len(packets) == 0 {
		fmt.Println("⚠ No data to export")
		return nil
	}

	fmt.Printf("✓ Exported %d packet(s)\n", len(packets))

	// Count total rows BEFORE processing:
	// compact меняет RecordsInPart, compress заменяет все строки одним блобом.
	totalRows := 0
	for _, pkt := range packets {
		totalRows += pkt.Header.RecordsInPart
	}
	fmt.Printf("✓ Total rows: %d\n", totalRows)
	recordOpMetrics(ctx, opts.TableName, int64(totalRows))

	chain, chainErr := buildExportChain(packets[0].Schema, opts)
	if chainErr != nil {
		return chainErr
	}

	// Open object storage once outside the loop (if needed).
	var store storage.ObjectStorage
	if opts.StorageCfg != nil {
		store, err = storage.New(*opts.StorageCfg)
		if err != nil {
			return fmt.Errorf("failed to open storage: %w", err)
		}
		defer func() { _ = store.Close() }()
	}

	total := len(packets)

	// stdout требует строгого порядка → последовательно.
	// Файлы и S3 независимы (разные имена/ключи) → параллельно.
	if opts.OutputFile == "" || opts.OutputFile == "-" {
		for i, pkt := range packets {
			if err := chain.ProcessPacket(ctx, pkt); err != nil {
				return err
			}
			if err := writePacket(ctx, pkt, i+1, total, opts, store); err != nil {
				return err
			}
			packets[i] = nil
		}
	} else {
		if err := parallelProcessAndWrite(ctx, packets, chain, total, opts, store); err != nil {
			return err
		}
	}

	if opts.EnableChecksum {
		fmt.Printf("✓ Checksums generated (xxh3)\n")
	}
	if opts.IntegrityV14 {
		if opts.MercuryURL != "" {
			fmt.Printf("✓ v1.4 integrity hashes stamped + registered in Mercury\n")
		} else {
			fmt.Printf("✓ v1.4 integrity hashes stamped (local only)\n")
		}
	}
	if opts.Encrypt && opts.EncryptLegacy {
		fmt.Printf("✓ AES-256-GCM encrypted (TDTP v1.3 whole-blob, keys stored in xZMercury, burn-on-read)\n")
		fmt.Printf("  Decrypt with: --import <file>.tdtp.enc --mercury-url %s\n", opts.MercuryURL)
	} else if opts.Encrypt {
		fmt.Printf("✓ AES-256-GCM encrypted (TDTP v1.5 section-level, keys stored in xZMercury, burn-on-read)\n")
		fmt.Printf("  Decrypt with: --import <file>.tdtp.xml --mercury-url %s\n", opts.MercuryURL)
	}

	return nil
}

// parallelProcessAndWrite обрабатывает и записывает пакеты параллельно.
// Пакеты независимы (разные файлы/S3-ключи) → каждый пакет обрабатывается
// в отдельной горутине. Размер пула = min(len(packets), runtime.NumCPU()).
func parallelProcessAndWrite(
	ctx context.Context,
	packets []*packet.DataPacket,
	chain *processors.PacketChain,
	total int,
	opts ExportOptions,
	store storage.ObjectStorage,
) error {
	workers := runtime.NumCPU()
	if workers > len(packets) {
		workers = len(packets)
	}

	type job struct {
		i   int
		pkt *packet.DataPacket
	}

	jobCh := make(chan job, len(packets))
	for i, pkt := range packets {
		jobCh <- job{i, pkt}
	}
	close(jobCh)

	errCh := make(chan error, workers)
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				if err := chain.ProcessPacket(ctx, j.pkt); err != nil {
					errCh <- err
					return
				}
				if err := writePacket(ctx, j.pkt, j.i+1, total, opts, store); err != nil {
					errCh <- err
					return
				}
				packets[j.i] = nil // освобождаем память сразу после записи
			}
		}()
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		if err != nil {
			return err
		}
	}
	return nil
}

// writePacket writes a single packet to the configured destination (S3, stdout, or local file).
//
// When opts.Encrypt is true, which format depends on opts.EncryptLegacy:
//   - false (--enc, default since v1.5): section-level encryption via
//     EncryptPacketV15 — QueryContext/Schema/Data go opaque, Header stays
//     plain. Result is still valid XML, written as a normal .tdtp.xml file
//     (or streamed to stdout — no binary-envelope restriction applies).
//   - true (--enc13): legacy whole-packet binary blob via EncryptPacket,
//     written with a ".tdtp.enc" extension (cannot go to stdout).
func writePacket(ctx context.Context, pkt *packet.DataPacket, n, total int, opts ExportOptions, store storage.ObjectStorage) error {
	switch {
	case store != nil && opts.Encrypt && opts.EncryptLegacy:
		// --enc13 → upload legacy binary blob to S3.
		key := opts.StorageKey
		if total > 1 {
			key = generatePacketFilename(opts.StorageKey, n, total)
		}
		key = encOutputKey(key)
		blob, uuid, err := EncryptPacket(ctx, pkt, opts.MercuryURL, pkt.Header.TableName)
		if err != nil {
			return fmt.Errorf("encrypt packet %d/%d: %w", n, total, err)
		}
		if err := uploadBlobToStorage(ctx, store, blob, key, uuid, pkt); err != nil {
			return err
		}
		if total == 1 {
			fmt.Printf("✓ Encrypted (v1.3)+uploaded: s3://%s/%s (uuid=%s)\n", opts.StorageCfg.S3.Bucket, key, uuid)
		} else {
			fmt.Printf("✓ Encrypted (v1.3)+uploaded packet %d/%d: s3://%s/%s (uuid=%s)\n", n, total, opts.StorageCfg.S3.Bucket, key, uuid)
		}

	case store != nil && opts.Encrypt:
		// --enc (v1.5) → upload still-valid-XML section-encrypted packet to S3.
		key := opts.StorageKey
		if total > 1 {
			key = generatePacketFilename(opts.StorageKey, n, total)
		}
		// Шифрование уже выполнено шагом цепочки (encryptProc): здесь пакет
		// сериализуется как любой другой. Раньше writePacket шифровал сам, и
		// это было единственное преобразование вне общего порядка.
		gen := packet.NewGenerator()
		xmlData, err := gen.ToXML(pkt, true)
		if err != nil {
			return fmt.Errorf("marshal encrypted packet %d/%d: %w", n, total, err)
		}
		uuid := pkt.Header.MessageID
		if err := uploadXMLBytesToStorage(ctx, store, xmlData, key, pkt); err != nil {
			return err
		}
		if total == 1 {
			fmt.Printf("✓ Encrypted (v1.5)+uploaded: s3://%s/%s (uuid=%s)\n", opts.StorageCfg.S3.Bucket, key, uuid)
		} else {
			fmt.Printf("✓ Encrypted (v1.5)+uploaded packet %d/%d: s3://%s/%s (uuid=%s)\n", n, total, opts.StorageCfg.S3.Bucket, key, uuid)
		}

	case store != nil:
		key := opts.StorageKey
		if total > 1 {
			key = generatePacketFilename(opts.StorageKey, n, total)
		}
		if err := uploadPacketToStorage(ctx, store, pkt, key); err != nil {
			return err
		}
		if total == 1 {
			fmt.Printf("✓ Uploaded to: s3://%s/%s\n", opts.StorageCfg.S3.Bucket, key)
		} else {
			fmt.Printf("✓ Uploaded packet %d/%d to: s3://%s/%s\n", n, total, opts.StorageCfg.S3.Bucket, key)
		}

	case opts.OutputFile == "" || opts.OutputFile == "-":
		if opts.Encrypt && opts.EncryptLegacy {
			return fmt.Errorf("--enc13 cannot be used with stdout output; specify --output file.tdtp.enc")
		}
		generator := packet.NewGenerator()
		xml, err := generator.ToXML(pkt, true)
		if err != nil {
			return fmt.Errorf("failed to marshal packet: %w", err)
		}
		fmt.Println(string(xml))

	default:
		filename := opts.OutputFile
		if total > 1 {
			filename = generatePacketFilename(opts.OutputFile, n, total)
		}
		switch {
		case opts.Encrypt && opts.EncryptLegacy:
			filename = encOutputKey(filename)
			blob, uuid, err := EncryptPacket(ctx, pkt, opts.MercuryURL, pkt.Header.TableName)
			if err != nil {
				return fmt.Errorf("encrypt packet %d/%d: %w", n, total, err)
			}
			if err := writeEncryptedBlobToFile(blob, filename); err != nil {
				return err
			}
			if total == 1 {
				fmt.Printf("✓ Encrypted (v1.3): %s (uuid=%s)\n", filename, uuid)
			} else {
				fmt.Printf("✓ Encrypted (v1.3) packet %d/%d: %s (uuid=%s)\n", n, total, filename, uuid)
			}

		case opts.Encrypt:
			// Зашифровано шагом цепочки; здесь только сериализация.
			gen := packet.NewGenerator()
			xmlData, err := gen.ToXML(pkt, true)
			if err != nil {
				return fmt.Errorf("marshal encrypted packet %d/%d: %w", n, total, err)
			}
			uuid := pkt.Header.MessageID
			if err := writeEncryptedBlobToFile(xmlData, filename); err != nil {
				return err
			}
			if total == 1 {
				fmt.Printf("✓ Encrypted (v1.5): %s (uuid=%s)\n", filename, uuid)
			} else {
				fmt.Printf("✓ Encrypted (v1.5) packet %d/%d: %s (uuid=%s)\n", n, total, filename, uuid)
			}

		default:
			if err := writePacketToFile(pkt, filename); err != nil {
				return err
			}
			if total == 1 {
				fmt.Printf("✓ Written to: %s\n", filename)
			} else {
				fmt.Printf("✓ Written packet %d/%d to: %s\n", n, total, filename)
			}
		}
	}
	return nil
}

// encOutputKey returns path/key with ".tdtp.enc" extension.
// If it already ends with ".tdtp.enc", returns as-is.
func encOutputKey(path string) string {
	lower := strings.ToLower(path)
	if strings.HasSuffix(lower, ".tdtp.enc") {
		return path
	}
	// Strip known TDTP extensions before appending.
	for _, suf := range []string{".tdtp.xml", ".tdtp", ".xml"} {
		if strings.HasSuffix(lower, suf) {
			return path[:len(path)-len(suf)] + ".tdtp.enc"
		}
	}
	return path + ".tdtp.enc"
}

// writeEncryptedBlobToFile writes raw bytes to path, creating parent
// directories as needed. Used both for --enc13's binary blob and for
// --enc's (v1.5) already-marshaled XML bytes — content-agnostic on
// purpose, it only needs to write what its caller already produced.
func writeEncryptedBlobToFile(blob []byte, path string) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("failed to create directory: %w", err)
		}
	}
	if err := os.WriteFile(path, blob, 0o600); err != nil {
		return fmt.Errorf("failed to write encrypted file: %w", err)
	}
	return nil
}

// uploadBlobToStorage uploads a binary blob (encrypted packet) to object storage.
func uploadBlobToStorage(ctx context.Context, store storage.ObjectStorage, blob []byte, key, packageUUID string, pkt *packet.DataPacket) error {
	meta := map[string]string{
		"table":        pkt.Header.TableName,
		"protocol":     "TDTP-ENC 1.0",
		"rows":         strconv.Itoa(pkt.Header.RecordsInPart),
		"package_uuid": packageUUID,
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- store.Put(ctx, key, pr, meta)
	}()

	if _, err := io.Copy(pw, bytes.NewReader(blob)); err != nil {
		pw.CloseWithError(err)
		<-errCh //nolint:errcheck // drain only: the write error below is the one reported
		return fmt.Errorf("failed to write to storage pipe: %w", err)
	}
	_ = pw.Close()

	if err := <-errCh; err != nil {
		return fmt.Errorf("storage Put failed: %w", err)
	}
	return nil
}

// uploadXMLBytesToStorage streams already-serialized XML bytes (a v1.5
// section-encrypted packet — EncryptPacketV15 already marshaled it once;
// reusing those bytes here avoids marshaling pkt a second time) to store
// via io.Pipe. pkt is used only for metadata (table name, row count) —
// note EncryptSections mutates pkt in place, so by this point pkt itself
// also reflects the encrypted state, not the original plaintext.
func uploadXMLBytesToStorage(ctx context.Context, store storage.ObjectStorage, xmlBytes []byte, key string, pkt *packet.DataPacket) error {
	meta := map[string]string{
		"table":    pkt.Header.TableName,
		"protocol": "TDTP 1.5",
		"rows":     strconv.Itoa(pkt.Header.RecordsInPart),
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- store.Put(ctx, key, pr, meta)
	}()

	if _, err := io.Copy(pw, bytes.NewReader(xmlBytes)); err != nil {
		pw.CloseWithError(err)
		<-errCh //nolint:errcheck // drain only: the write error below is the one reported
		return fmt.Errorf("failed to write to storage pipe: %w", err)
	}
	_ = pw.Close()

	if err := <-errCh; err != nil {
		return fmt.Errorf("storage Put failed: %w", err)
	}
	return nil
}

// uploadPacketToStorage serializes pkt to XML and streams it to store via io.Pipe.
// Metadata includes table name, row count, and checksum (if present).
func uploadPacketToStorage(ctx context.Context, store storage.ObjectStorage, pkt *packet.DataPacket, key string) error {
	generator := packet.NewGenerator()
	xmlBytes, err := generator.ToXML(pkt, true)
	if err != nil {
		return fmt.Errorf("failed to marshal packet: %w", err)
	}

	meta := map[string]string{
		"table":    pkt.Header.TableName,
		"protocol": "TDTP 1.0",
		"rows":     strconv.Itoa(pkt.Header.RecordsInPart),
	}
	if pkt.Data.Checksum != "" {
		meta["checksum"] = pkt.Data.Checksum
	}

	// io.Pipe: uploader reads from pr while we write to pw concurrently.
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- store.Put(ctx, key, pr, meta)
	}()

	if _, err := io.Copy(pw, bytes.NewReader(xmlBytes)); err != nil {
		pw.CloseWithError(err)
		<-errCh //nolint:errcheck // drain only: the write error below is the one reported
		return fmt.Errorf("failed to write to storage pipe: %w", err)
	}
	_ = pw.Close()

	if err := <-errCh; err != nil {
		return fmt.Errorf("storage Put failed: %w", err)
	}
	return nil
}

// writePacketToFile writes a TDTP packet to a file
func writePacketToFile(pkt *packet.DataPacket, filename string) error {
	// Ensure directory exists
	dir := filepath.Dir(filename)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("failed to create directory: %w", err)
		}
	}

	// Marshal to XML
	generator := packet.NewGenerator()
	xml, err := generator.ToXML(pkt, true)
	if err != nil {
		return fmt.Errorf("failed to marshal packet: %w", err)
	}

	// Write to file
	if err := os.WriteFile(filename, xml, 0o600); err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}

	return nil
}

// generatePacketFilename generates filename for packet N of total
func generatePacketFilename(baseFile string, n, total int) string {
	ext := filepath.Ext(baseFile)
	base := baseFile[:len(baseFile)-len(ext)]
	return fmt.Sprintf("%s_part_%d_of_%d%s", base, n, total, ext)
}

// compressPacketData compresses the Data section of a packet using the specified algorithm.
// and optionally generates XXH3 checksum for data integrity verification
func compressPacketData(pkt *packet.DataPacket, level int, algo string, enableChecksum, columnar bool) error {
	return compressPacketDataWithDelta(pkt, level, algo, enableChecksum, columnar, false)
}

func compressPacketDataWithDelta(pkt *packet.DataPacket, level int, algo string, enableChecksum, columnar, delta bool) error {
	// Materialize rawRows (GenerateReference fast-path) before compression.
	// MaterializeRows() очищает rawRows — иначе writePacketTo пишет fast-path вместо сжатых данных.
	pkt.MaterializeRows()
	if len(pkt.Data.Rows) == 0 {
		return nil
	}

	// --columnar на сжатом пути перекладывается ЗДЕСЬ, между хешем и сжатием.
	//
	// Порядок не произволен. ComputeIntegrity уже отработал выше и накрыл
	// построчные значения — так и задумано: «Hash covers plain-text rows BEFORE
	// compression». Транспонируй раньше — хеш накрыл бы колонки, а читатель,
	// развернувший их обратно в строки, посчитал бы хеш по строкам и получил
	// расхождение на каждом пакете. Ровно тем же способом ломался
	// --integrity --mercury-url, когда @MRC добавляли после ComputeIntegrity.
	//
	// Раскладка не идёт через materializeForWrite, потому что после сжатия
	// Data.Rows — это один блоб, и перекладывать там уже нечего.
	// EnsureColumnar идемпотентна: на пути с TDTQL-запросом раскладку мог уже
	// применить писатель, и второе транспонирование приняло бы колонки за строки.
	if columnar {
		packet.EnsureColumnar(pkt)
	}

	if algo == "" {
		algo = processors.AlgoZstd
	}

	// Extract row values
	rows := make([]string, len(pkt.Data.Rows))
	for i, row := range pkt.Data.Rows {
		rows[i] = row.Value
	}

	// Compress
	compressed, stats, err := processors.CompressDataForTdtpAlgo(rows, algo, level)
	if err != nil {
		return err
	}

	wireAlgo := algo
	if delta && pkt.Data.Layout == packet.LayoutColumns {
		best := len(compressed)
		var chosen string
		try := func(prepared []string) error {
			candidate, _, err := processors.CompressDataForTdtpAlgo(prepared, algo, level)
			if err != nil {
				return err
			}
			// The mode map is in candidate. Count the longer XML attribute too.
			if len(candidate)+len(packet.ColumnDeltaV1Suffix) < best {
				best = len(candidate) + len(packet.ColumnDeltaV1Suffix)
				chosen = candidate
			}
			return nil
		}
		if prepared, ok := packet.EncodeColumnDeltas(pkt.Schema, rows); ok {
			if err := try(prepared); err != nil {
				return err
			}
			// A date/time column helps only when the values run roughly in order;
			// when the full encoding has one, also try integers alone and keep
			// whichever compresses smaller.
			if strings.Contains(prepared[0], "2") {
				if ints, ok := packet.EncodeIntegerColumnDeltas(pkt.Schema, rows); ok {
					if err := try(ints); err != nil {
						return err
					}
				}
			}
		}
		if chosen != "" {
			compressed = chosen
			wireAlgo += packet.ColumnDeltaV1Suffix
			stats.CompressedSize = len(compressed)
			stats.Ratio = float64(stats.OriginalSize) / float64(stats.CompressedSize)
		}
	}

	// Generate checksum if enabled (hash compressed Base64 data for efficiency)
	if enableChecksum {
		checksum := processors.ComputeChecksum([]byte(compressed))
		pkt.Data.Checksum = checksum
	}

	// Update packet with compressed data
	pkt.Data.Compression = wireAlgo
	pkt.Data.Rows = []packet.Row{{Value: compressed}}

	// Compression is a v1.2 feature — stamp the version so the packet
	// describes itself correctly (BumpVersion never lowers a higher
	// stamp, e.g. 1.4 from an earlier integrity step).
	packet.BumpVersion(pkt, "1.2")

	// Log compression stats
	fmt.Printf("  → Compressed: %d → %d bytes (ratio: %.2fx)\n",
		stats.OriginalSize, stats.CompressedSize, stats.Ratio)
	if enableChecksum {
		fmt.Printf("  → Checksum: %s\n", pkt.Data.Checksum)
	}

	return nil
}

// decompressPacketData decompresses the Data section of a packet.
// Алгоритм определяется из pkt.Data.Compression — поддерживает zstd и kanzi.
func decompressPacketData(pkt *packet.DataPacket) error {
	checksum := pkt.Data.Checksum // captured before DecompressPacket clears it
	wasCompressed := pkt.Data.Compression != ""
	if err := processors.DecompressPacket(context.Background(), pkt); err != nil {
		return err
	}
	if wasCompressed && checksum != "" {
		fmt.Printf("  ✓ Checksum validated: %s\n", checksum)
	}
	return nil
}

// IsCompressedFile checks if filename suggests compressed content
func IsCompressedFile(filename string) bool {
	return strings.HasSuffix(strings.ToLower(filename), ".zst") ||
		strings.HasSuffix(strings.ToLower(filename), ".zstd")
}

// buildExportChain собирает цепочку преобразований по опциям экспорта.
//
// Вынесена из ExportTable, потому что потоковому пути цепочка нужна ДО чтения
// данных: он обрабатывает часть сразу, как она собрана, и второго прохода по
// таблице у него нет. Обычный путь строил её после получения пакетов и брал
// схему из packets[0]; здесь схема передаётся явно, и оба пути получают
// одинаковый план.
func buildExportChain(schema packet.Schema, opts ExportOptions) (*processors.PacketChain, error) {
	// Порядок шагов берётся из pkg/transform, а не из очереди вызовов ниже.
	//
	// Раньше он держался на том, что каждый добавляющий шаг прочитал все
	// комментарии вида "MUST run before ComputeIntegrity". За месяц так
	// набралось три бага, и все — про стык между шагами, а не про сами
	// преобразования. Теперь ограничения объявлены у шага один раз, план
	// строится из них, а этот код лишь раскладывает готовые шаги по плану.
	steps := map[string]processors.PacketProcessor{}

	if opts.ProcessorMgr != nil && opts.ProcessorMgr.HasProcessors() {
		steps[transform.StageRowProcessors] = opts.ProcessorMgr
	}

	if opts.Compact {
		fixedNames := BuildFixedFieldsForExport(schema, opts.FixedFields)
		if len(fixedNames) == 0 {
			fmt.Println("⚠ compact requested but no fixed fields found (use --fixed-fields or add _ prefix to view columns)")
		} else {
			fmt.Printf("Applying compact format (fixed: %s)...\n", strings.Join(fixedNames, ", "))
			steps[transform.StageCompact] = &compactProc{fixedNames: fixedNames, writeTail: opts.CompactTail}
		}
	}

	// v1.4 integrity: runs BEFORE compression so hashes cover plain-text rows.
	//
	// Mandatory (not opt-in) whenever v1.5 encryption is active, even if
	// --integrity wasn't passed explicitly: VerifyAndPrepare's consumer-side
	// pre-flight runs for any packet with Version >= "1.4" and treats an
	// empty XXH3 as a hard block (ErrHashNotRegistered), not "wasn't
	// requested". A v1.5-encrypted packet that skipped this would be
	// unimportable the moment --mercury-url is set — which v1.5 decryption
	// itself always requires. See pkg/pipeline/produce.go's doc comment for
	// the full explanation; this is not a v1.5-specific security feature,
	// it's v1.4's existing gate being satisfied unconditionally so v1.5
	// doesn't regress it.
	needsIntegrity := opts.IntegrityV14 || (opts.Encrypt && !opts.EncryptLegacy)
	if needsIntegrity {
		caller := opts.MercuryCaller
		if caller == "" {
			caller = "tdtpcli"
		}
		var mclient *mercury.Client
		if opts.MercuryURL != "" {
			mclient = mercury.NewClient(opts.MercuryURL, 5000)
			fmt.Printf("v1.4 integrity + Mercury registration (%s, caller=%s)...\n",
				opts.MercuryURL, caller)
		} else {
			fmt.Printf("v1.4 integrity (local hashes only, no Mercury registration)...\n")
		}
		steps[transform.StageIntegrity] = &integrityProc{mercuryClient: mclient, mercuryURL: opts.MercuryURL, caller: caller}
	}

	if opts.Compress {
		fmt.Printf("Compressing data (algo: %s, level %d)...\n", opts.CompressAlgo, opts.CompressLevel)
		steps[transform.StageCompress] = &compressProc{algo: opts.CompressAlgo, level: opts.CompressLevel,
			checksum: opts.EnableChecksum, columnar: opts.Columnar, delta: opts.ColumnDelta}
	}

	if opts.Columnar {
		steps[transform.StageColumnar] = &columnarProc{}
	}

	// v1.5 шифрование — шаг цепочки; порядок относительно сжатия и целостности
	// задан реестром, а не тем, что writePacket вызывается последним.
	var encUUIDs []string
	if opts.Encrypt && !opts.EncryptLegacy {
		steps[transform.StageEncrypt] = &encryptProc{mercuryURL: opts.MercuryURL, uuids: &encUUIDs}
	}

	// Раскладка по плану. Несовместимый набор отвергается ЗДЕСЬ, до первого
	// записанного байта, а не проявляется у получателя.
	enabled := make([]string, 0, len(steps))
	for name := range steps {
		enabled = append(enabled, name)
	}
	plan, planErr := transform.Plan(enabled)
	if planErr != nil {
		return nil, fmt.Errorf("incompatible transform options: %w", planErr)
	}
	chain := processors.NewPacketChain()
	for _, name := range plan {
		chain.Add(steps[name])
	}
	return chain, nil
}

// reportParseFailures prints, once an export through a is done, the values
// its converter could not handle as their declared type. Each one went into
// the packet as it came (or, for JSON, was replaced), and without this the
// export reported success with only a per-cell log line as evidence.
func reportParseFailures(w io.Writer, a any) {
	r, ok := a.(base.ParseFailureReporter)
	if !ok {
		return
	}
	for _, f := range r.ParseFailures() {
		_, _ = fmt.Fprintf(w, "⚠ %s\n", f)
	}
}
