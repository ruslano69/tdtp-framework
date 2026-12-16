package etl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ruslano69/tdtp-framework/pkg/brokers"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/mercury"
	"github.com/ruslano69/tdtp-framework/pkg/pipeline"
	"github.com/ruslano69/tdtp-framework/pkg/processors"
	"github.com/ruslano69/tdtp-framework/pkg/resilience"
	"github.com/ruslano69/tdtp-framework/pkg/storage"
	"github.com/ruslano69/tdtp-framework/pkg/xlsx"
)

// ExportResult представляет результат экспорта
type ExportResult struct {
	OutputType   string
	Destination  string
	RowsExported int
	Error        error
}

// Exporter отвечает за экспорт результатов ETL
type Exporter struct {
	config         OutputConfig
	security       SecurityConfig
	packageUUID    string
	pipelineName   string
	pipelineCtx    *packet.PipelineContext    // метаданные pipeline (v1.4), встраиваются в каждую часть
	mercuryBinder  processors.MercuryBinder   // опциональная замена mercury.Client (dev-режим, тесты)
	preExportChain *processors.Chain          // процессоры маскирования/нормализации/валидации перед экспортом
	cb             *resilience.CircuitBreaker // circuit breaker для primary-канала (nil = без CB)
	fast           bool                       // performance.fast: skip DetectAndApply in GenerateReference
}

// SetFast propagates the performance.fast flag so packet generation skips
// SpecialValues detection (DetectAndApply). Per-output TDTP.Fast takes
// precedence; this is the global fallback from PipelineConfig.Performance.Fast.
func (e *Exporter) SetFast(fast bool) {
	e.fast = fast
}

// resolveHashRegistrar returns a pipeline.HashRegistrar for the integrity
// step (mandatory when v1.5 encryption is active, opt-in via
// TDTPOutputConfig.Integrity otherwise): e.mercuryBinder if it also
// implements HashRegistrar (the same dev-mode/test substitute already used
// for BindKey), else a production mercury.Client built from
// e.security.MercuryURL — or nil when that URL is empty.
//
// nil is not an error case: ComputeAndRegisterIntegrity treats a nil
// registrar as "compute the local xxh3 hashes, skip registration" — the
// same local-only mode CLI's --integrity falls back to without
// --mercury-url (buildExportChain leaves mclient nil there for the same
// reason). Returning a real mercury.Client pointed at an empty URL instead
// would make RegisterHash dial that empty URL and fail every plain
// `integrity: true` pipeline that has no Mercury configured — encryption's
// own path never hit this because v1.5 key binding already requires
// security.mercury_url to be set.
func (e *Exporter) resolveHashRegistrar() pipeline.HashRegistrar {
	if hr, ok := e.mercuryBinder.(pipeline.HashRegistrar); ok {
		return hr
	}
	if e.security.MercuryURL == "" {
		return nil
	}
	return mercury.NewClient(e.security.MercuryURL, e.security.MercuryTimeoutMs)
}

// newGenerator returns a Generator configured with the effective fast flag:
// per-output TDTP.Fast OR the global performance.fast (e.fast).
func (e *Exporter) newGenerator() *packet.Generator {
	g := packet.NewGenerator()
	if e.fast || (e.config.TDTP != nil && e.config.TDTP.Fast) {
		g.SetSkipSpecialValues(true)
	}
	return g
}

// rabbitMQBrokerConfig переводит RabbitMQOutputConfig в brokers.Config —
// общая для exportToRabbitMQ и ExportStream, вместо двух копий литерала.
func rabbitMQBrokerConfig(cfg *RabbitMQOutputConfig) brokers.Config {
	return brokers.Config{
		Type:     "rabbitmq",
		Host:     cfg.Host,
		Port:     cfg.Port,
		User:     cfg.User,
		Password: cfg.Password,
		Queue:    cfg.Queue,
		VHost:    cfg.VHost,
		Durable:  true, // Очередь переживает перезапуск
	}
}

// NewExporter создает новый экспортер
func NewExporter(config OutputConfig) *Exporter {
	e := &Exporter{config: config}

	// Инициализируем circuit breaker если задан fallback-канал
	if config.Fallback != nil {
		cbCfg := resilience.DefaultConfig("output-primary")
		if config.Resilience != nil {
			if config.Resilience.MaxFailures > 0 {
				cbCfg.MaxFailures = uint32(config.Resilience.MaxFailures) //nolint:gosec
			}
			if config.Resilience.TimeoutSec > 0 {
				cbCfg.Timeout = time.Duration(config.Resilience.TimeoutSec) * time.Second
			}
		}
		if cb, err := resilience.New(cbCfg); err == nil {
			e.cb = cb
		}
	}

	return e
}

// WithSecurity добавляет конфигурацию шифрования.
// Вызывается из processor.go когда output.tdtp.encryption: true.
func (e *Exporter) WithSecurity(sec SecurityConfig, packageUUID, pipelineName string) *Exporter {
	e.security = sec
	e.packageUUID = packageUUID
	e.pipelineName = pipelineName
	return e
}

// WithMercuryBinder устанавливает замену Mercury-клиента (dev-режим, тесты).
// Если не вызван — exportEncrypted создаёт mercury.NewClient() из SecurityConfig.
func (e *Exporter) WithMercuryBinder(binder processors.MercuryBinder) *Exporter {
	e.mercuryBinder = binder
	return e
}

// WithPreExportChain устанавливает цепочку процессоров, которая применяется к данным
// перед каждым экспортом (маскирование, нормализация, валидация).
func (e *Exporter) WithPreExportChain(chain *processors.Chain) *Exporter {
	e.preExportChain = chain
	return e
}

// WithPipelineContext встраивает метаданные pipeline в каждую часть TDTP-пакета (v1.4).
func (e *Exporter) WithPipelineContext(ctx *packet.PipelineContext) *Exporter {
	e.pipelineCtx = ctx
	return e
}

// applyPreExport применяет preExportChain к строкам пакета in-place.
// Если цепочка не задана или пуста — no-op.
func (e *Exporter) applyPreExport(ctx context.Context, pkt *packet.DataPacket) error {
	if e.preExportChain == nil || e.preExportChain.IsEmpty() {
		return nil
	}
	rows := pkt.GetRows()
	processed, err := e.preExportChain.Process(ctx, rows, pkt.Schema)
	if err != nil {
		return fmt.Errorf("pre-export processor failed: %w", err)
	}
	// SetRows, а не присваивание Data: оно сбрасывает rawRows, без чего писатель
	// вывел бы исходные строки мимо всей цепочки, и поправляет RecordsInPart —
	// валидатор в режиме filter удаляет строки, и заголовок иначе врёт.
	pkt.SetRows(processed)
	// Замаскированная колонка перестаёт быть INTEGER/DATE/UUID/VARCHAR(n): без смены типа на TEXT
	// пакет не соответствует своей схеме, и импорт или XLSX на нём ломаются.
	pkt.Schema = e.preExportChain.TransformSchema(pkt.Schema)
	return nil
}

// Export экспортирует DataPacket в сконфигурированный выход.
// Если настроен fallback-канал, при любой ошибке primary автоматически
// переключается на резервный канал (Smart Failover через circuit breaker).
func (e *Exporter) Export(ctx context.Context, dataPacket *packet.DataPacket) (*ExportResult, error) {
	if dataPacket == nil {
		return nil, fmt.Errorf("data packet is nil")
	}

	// Маскирование, нормализация и валидация — здесь, один раз и до выбора
	// канала. Пока вызов стоял в отдельных ветках, XLSX и пакетная отправка в
	// RabbitMQ и Kafka уходили с немаскированными данными. А повтор в fallback
	// после primary применил бы цепочку к тем же строкам дважды.
	if err := e.applyPreExport(ctx, dataPacket); err != nil {
		return nil, err
	}

	// Если fallback не настроен — обычный экспорт без CB
	if e.config.Fallback == nil || e.cb == nil {
		return e.exportDirect(ctx, dataPacket, e.config)
	}

	// Smart Failover: primary через circuit breaker, при ошибке — fallback
	result := &ExportResult{
		OutputType:   e.config.Type,
		Destination:  e.getDestination(),
		RowsExported: len(dataPacket.Data.Rows),
	}

	var primaryErr error
	cbErr := e.cb.ExecuteWithImmediateFallback(
		ctx,
		func(ctx context.Context) error {
			_, err := e.exportDirect(ctx, dataPacket, e.config)
			return err
		},
		func(ctx context.Context) error {
			fbExporter := &Exporter{
				config:         *e.config.Fallback,
				security:       e.security,
				packageUUID:    e.packageUUID,
				pipelineName:   e.pipelineName,
				mercuryBinder:  e.mercuryBinder,
				preExportChain: e.preExportChain,
			}
			fbResult, err := fbExporter.exportDirect(ctx, dataPacket, *e.config.Fallback)
			if err == nil && fbResult != nil {
				// Сообщаем куда реально ушли данные
				result.OutputType = fbResult.OutputType + "(fallback)"
				result.Destination = fbResult.Destination
			}
			return err
		},
		func(reason string) {
			primaryErr = fmt.Errorf("primary output failed: %s", reason)
			fmt.Printf("  ⚠ Smart Failover: switching to fallback (%s → %s). Reason: %s\n",
				e.config.Type, e.config.Fallback.Type, reason)
		},
	)

	if cbErr != nil {
		result.Error = cbErr
		return result, cbErr
	}

	// Если было переключение на fallback, логируем но не фейлим pipeline
	if primaryErr != nil {
		fmt.Printf("  ✓ Delivered via fallback channel (%s). CB state: %s\n",
			e.config.Fallback.Type, e.cb.State())
	}

	return result, nil
}

// exportDirect выполняет экспорт напрямую без CB/fallback логики
func (e *Exporter) exportDirect(ctx context.Context, dataPacket *packet.DataPacket, cfg OutputConfig) (*ExportResult, error) {
	result := &ExportResult{
		OutputType:   cfg.Type,
		RowsExported: len(dataPacket.Data.Rows),
	}

	// Вычисляем destination для результата
	tmpExporter := &Exporter{config: cfg}
	result.Destination = tmpExporter.getDestination()

	switch cfg.Type {
	case "tdtp":
		err := e.exportToTDTP(ctx, dataPacket)
		result.Error = err
		return result, err

	case "rabbitmq":
		err := e.exportToRabbitMQ(ctx, dataPacket)
		result.Error = err
		return result, err

	case "kafka":
		err := e.exportToKafka(ctx, dataPacket)
		result.Error = err
		return result, err

	case "xlsx":
		err := e.exportToXLSX(dataPacket)
		result.Error = err
		return result, err

	default:
		err := fmt.Errorf("unsupported output type: %s", cfg.Type)
		result.Error = err
		return result, err
	}
}

// exportToTDTP экспортирует в TDTP XML файл(ы).
// Использует GenerateReference для сплита на части (тот же путь что и --export).
// При включённом encryption каждая часть шифруется отдельно.
func (e *Exporter) exportToTDTP(ctx context.Context, dataPacket *packet.DataPacket) error {
	if e.config.TDTP == nil {
		return fmt.Errorf("TDTP config is not set")
	}
	destination := e.config.TDTP.Destination
	if destination == "" {
		return fmt.Errorf("TDTP destination is not set")
	}

	// Расщепляем на части через GenerateReference (тот же лимит ~3.8MB что и --export).
	generator := e.newGenerator()
	if e.config.TDTP.PacketSizeMB > 0 {
		generator.SetMaxMessageSize(packet.PacketSizeBudget(e.config.TDTP.PacketSizeMB))
	}
	rows := dataPacket.GetRows()
	parts, err := generator.GenerateReference(dataPacket.Header.TableName, dataPacket.Schema, rows)
	if err != nil {
		return fmt.Errorf("failed to generate parts: %w", err)
	}

	// The integrity step needs a registrar shared across all parts — one
	// instance, not one per part. Two independent triggers, same as CLI's
	// needsIntegrity: v1.5 encryption requires it unconditionally; plain
	// TDTPOutputConfig.Integrity requests it on its own, encryption or not.
	var integrityRegistrar pipeline.HashRegistrar
	if e.config.TDTP.Integrity || (e.config.TDTP.Encryption && !e.config.TDTP.EncryptionV13) {
		integrityRegistrar = e.resolveHashRegistrar()
	}

	for _, part := range parts {
		// Встраиваем метаданные pipeline (v1.4) если заданы
		if e.pipelineCtx != nil {
			part.PipelineContext = e.pipelineCtx
		}

		// Resolved before the integrity step, not after: when registration
		// fails this is where the error packet has to land.
		partDest := tdtpPartDestination(destination, part.Header.PartNumber, part.Header.TotalParts)

		// compact/integrity/columnar/compress, in pkg/transform's order —
		// see buildTDTPChain and CLAUDE.md's "Adding a format or a
		// transformation".
		chain, err := e.buildTDTPChain(integrityRegistrar, part)
		if err != nil {
			return fmt.Errorf("part %d: %w", part.Header.PartNumber, err)
		}
		if err := chain.ProcessPacket(ctx, part); err != nil {
			var intErr *integrityStepError
			if errors.As(err, &intErr) {
				// Plaintext must never be written in place of a failed
				// integrity step, and writing nothing is silence — the
				// error packet takes the data's place at the destination.
				wrapped := fmt.Errorf("integrity for part %d: %w", part.Header.PartNumber, intErr.err)
				if writeErr := e.writeErrorPacket(ctx, generator, partDest, mercury.ErrorCode(intErr.err), wrapped.Error()); writeErr != nil {
					return fmt.Errorf("write error packet after integrity failure for part %d: %w",
						part.Header.PartNumber, writeErr)
				}
				return wrapped
			}
			return fmt.Errorf("part %d: %w", part.Header.PartNumber, err)
		}

		if e.config.TDTP.Encryption && e.config.TDTP.EncryptionV13 {
			// Legacy v1.3 whole-blob: XML is generated first, then the
			// entire blob becomes the ciphertext plaintext.
			xmlData, err := generator.ToXML(part, true)
			if err != nil {
				return fmt.Errorf("failed to generate XML for part %d: %w", part.Header.PartNumber, err)
			}
			if err := e.exportEncrypted(ctx, generator, xmlData, partDest); err != nil {
				return err
			}
			continue
		}

		if e.config.TDTP.Encryption {
			// v1.5 section-level: EncryptSections mutates part in place
			// (QueryContext/Schema/Data go opaque, Header stays plain) —
			// marshal happens AFTER, inside exportEncryptedV15, so it
			// serializes the encrypted state, not the original plaintext.
			if err := e.exportEncryptedV15(ctx, generator, part, partDest); err != nil {
				return err
			}
			continue
		}

		xmlData, err := generator.ToXML(part, true)
		if err != nil {
			return fmt.Errorf("failed to generate XML for part %d: %w", part.Header.PartNumber, err)
		}

		if storage.IsRemote(partDest) {
			if err := e.uploadToStorage(ctx, xmlData, partDest, part); err != nil {
				return err
			}
		} else {
			if err := os.WriteFile(partDest, xmlData, 0o600); err != nil {
				return fmt.Errorf("failed to write part %d: %w", part.Header.PartNumber, err)
			}
		}
	}
	return nil
}

// tdtpPartDestination формирует имя файла/ключа для конкретной части.
// Одна часть: destination без суффикса.
// Несколько частей: base_part_N_of_Total.ext
func tdtpPartDestination(destination string, partNum, totalParts int) string {
	if totalParts <= 1 {
		return destination
	}
	ext := ""
	base := destination
	if idx := lastSep(destination); idx > 0 {
		name := destination[idx+1:]
		dir := destination[:idx+1]
		if dot := strings.LastIndex(name, "."); dot >= 0 {
			ext = name[dot:]
			base = dir + name[:dot]
		}
	} else if dot := strings.LastIndex(destination, "."); dot >= 0 {
		ext = destination[dot:]
		base = destination[:dot]
	}
	return fmt.Sprintf("%s_part_%d_of_%d%s", base, partNum, totalParts, ext)
}

// uploadToStorage стримит xmlData в S3-совместимое хранилище через io.Pipe.
// Метаданные пакета (таблица, строки) сохраняются как x-amz-meta-tdtp-* заголовки.
func (e *Exporter) uploadToStorage(ctx context.Context, data []byte, destination string, pkt *packet.DataPacket) error {
	tdtpCfg := e.config.TDTP
	if tdtpCfg == nil || tdtpCfg.S3 == nil {
		return fmt.Errorf("etl: S3 config is required for remote destination %s", destination)
	}

	_, uriBucket, key, _ := storage.ParseURI(destination)
	s3cfg := *tdtpCfg.S3
	if uriBucket != "" {
		s3cfg.Bucket = uriBucket
	}

	store, err := storage.New(storage.Config{Type: "s3", S3: s3cfg})
	if err != nil {
		return fmt.Errorf("etl: failed to open storage: %w", err)
	}
	defer func() { _ = store.Close() }()

	meta := map[string]string{
		"protocol": "TDTP 1.0",
		"pipeline": e.pipelineName,
	}
	if pkt != nil {
		meta["table"] = pkt.Header.TableName
		meta["rows"] = strconv.Itoa(len(pkt.Data.Rows))
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() { errCh <- store.Put(ctx, key, pr, meta) }()

	if _, err := io.Copy(pw, bytes.NewReader(data)); err != nil {
		pw.CloseWithError(err)
		<-errCh //nolint:errcheck // drain only: the write error below is the one reported
		return fmt.Errorf("etl: upload pipe write failed: %w", err)
	}
	_ = pw.Close()

	if err := <-errCh; err != nil {
		return fmt.Errorf("etl: storage Put failed: %w", err)
	}
	fmt.Printf("  → Uploaded to: %s\n", destination)
	return nil
}

// exportEncrypted выполняет UUID-binding, шифрует xmlData и записывает в destination.
// При недоступности xZMercury записывает error-пакет и возвращает исходную ошибку Mercury
// (не nil) — вызывающий код проверяет errors.Is(err, mercury.Err*) и завершает pipeline с exit 0.
// Незашифрованные данные НЕ записываются никогда.
func (e *Exporter) exportEncrypted(ctx context.Context, generator *packet.Generator, xmlData []byte, destination string) error {
	if e.packageUUID == "" {
		return fmt.Errorf("encryption enabled but packageUUID not set")
	}

	// Выбираем Mercury-клиент: кастомный (DevClient / тесты) или production-клиент по конфигу
	var binder processors.MercuryBinder
	if e.mercuryBinder != nil {
		binder = e.mercuryBinder
	} else {
		binder = mercury.NewClient(e.security.MercuryURL, e.security.MercuryTimeoutMs)
	}

	serverSecret := e.security.ServerSecret
	if serverSecret == "" {
		serverSecret = os.Getenv("MERCURY_SERVER_SECRET")
	}
	encryptor := processors.NewFileEncryptor(binder, serverSecret, e.packageUUID, e.pipelineName)

	result, errCode, encErr := encryptor.Encrypt(ctx, xmlData)
	if encErr != nil {
		// xZMercury недоступен или HMAC не прошёл — записываем error-пакет
		if writeErr := e.writeErrorPacket(ctx, generator, destination, errCode, encErr.Error()); writeErr != nil {
			return fmt.Errorf("write error packet after mercury failure: %w", writeErr)
		}
		// Возвращаем исходную Mercury-ошибку: resultlog увидит completed_with_errors,
		// а pipeline-команда проверит errors.Is и завершится с exit 0.
		return encErr
	}

	// Записываем зашифрованный блоб
	if storage.IsRemote(destination) {
		return e.uploadToStorage(ctx, result.Encrypted, destination, nil)
	}
	if err := processors.WriteEncrypted(destination, result.Encrypted); err != nil {
		return fmt.Errorf("write encrypted output: %w", err)
	}
	return nil
}

// exportEncryptedV15 шифрует part TDTP v1.5 section-level форматом
// (QueryContext/Schema/Data становятся ciphertext, Header остаётся plain
// XML) и записывает результат в destination. Ключ привязывается к
// part.Header.MessageID — не к e.packageUUID — потому что консьюмер должен
// суметь прочитать uuid прямо из Header без расшифровки; каждая часть
// multi-part сообщения уже несёт свой уникальный MessageID
// (GenerateReference добавляет суффикс "-P{n}"), так что вызов этой
// функции один раз на часть — весь необходимый multi-part флоу, без
// специальной обработки (см. docs/tdtp-protocol-schema.md → "v1.5" →
// "Multi-part packets").
//
// При недоступности xZMercury записывает error-пакет и возвращает исходную
// ошибку Mercury, как exportEncrypted — тот же контракт с вызывающим кодом.
func (e *Exporter) exportEncryptedV15(ctx context.Context, generator *packet.Generator, part *packet.DataPacket, destination string) error {
	packageUUID := part.Header.MessageID
	if packageUUID == "" {
		return fmt.Errorf("v1.5 encryption requires part.Header.MessageID to be set")
	}

	var binder processors.MercuryBinder
	if e.mercuryBinder != nil {
		binder = e.mercuryBinder
	} else {
		binder = mercury.NewClient(e.security.MercuryURL, e.security.MercuryTimeoutMs)
	}

	serverSecret := e.security.ServerSecret
	if serverSecret == "" {
		serverSecret = os.Getenv("MERCURY_SERVER_SECRET")
	}
	encryptor := processors.NewFileEncryptor(binder, serverSecret, packageUUID, e.pipelineName)

	errCode, encErr := encryptor.EncryptSectionsV15(ctx, part)
	if encErr != nil {
		if writeErr := e.writeErrorPacket(ctx, generator, destination, errCode, encErr.Error()); writeErr != nil {
			return fmt.Errorf("write error packet after mercury failure: %w", writeErr)
		}
		return encErr
	}

	xmlData, err := generator.ToXML(part, true)
	if err != nil {
		return fmt.Errorf("failed to generate XML for encrypted part %d: %w", part.Header.PartNumber, err)
	}

	if storage.IsRemote(destination) {
		return e.uploadToStorage(ctx, xmlData, destination, part)
	}
	if err := os.WriteFile(destination, xmlData, 0o600); err != nil {
		return fmt.Errorf("failed to write encrypted part %d: %w", part.Header.PartNumber, err)
	}
	return nil
}

// writeErrorPacket записывает стандартный TDTP error-пакет в destination вместо данных.
// Незашифрованный результат НЕ записывается. Pipeline завершается с exit 0.
func (e *Exporter) writeErrorPacket(ctx context.Context, generator *packet.Generator, destination, errorCode, errorMessage string) error {
	gen := packet.NewGenerator()
	errPacket, err := gen.GenerateError(e.packageUUID, e.pipelineName, errorCode, errorMessage)
	if err != nil {
		return fmt.Errorf("generate error packet: %w", err)
	}

	xmlData, err := generator.ToXML(errPacket, true)
	if err != nil {
		return fmt.Errorf("serialize error packet: %w", err)
	}

	if storage.IsRemote(destination) {
		return e.uploadToStorage(ctx, xmlData, destination, nil)
	}
	if err := os.WriteFile(destination, xmlData, 0o600); err != nil {
		return fmt.Errorf("write error packet: %w", err)
	}
	// Возвращаем nil — pipeline завершается штатно (exit 0)
	return nil
}

// exportToRabbitMQ экспортирует в RabbitMQ
func (e *Exporter) exportToRabbitMQ(ctx context.Context, dataPacket *packet.DataPacket) error {
	if e.config.RabbitMQ == nil {
		return fmt.Errorf("RabbitMQ config is not set")
	}

	cfg := e.config.RabbitMQ

	// Создаем broker
	broker, err := brokers.New(rabbitMQBrokerConfig(cfg))
	if err != nil {
		return fmt.Errorf("failed to create RabbitMQ broker: %w", err)
	}

	// Подключаемся
	if err := broker.Connect(ctx); err != nil {
		return fmt.Errorf("failed to connect to RabbitMQ: %w", err)
	}
	defer func() { _ = broker.Close() }()

	// Встраиваем метаданные pipeline (v1.4) если заданы
	if e.pipelineCtx != nil {
		dataPacket.PipelineContext = e.pipelineCtx
	}

	// Генерируем XML из пакета
	generator := packet.NewGenerator()
	xmlData, err := generator.ToXML(dataPacket, false) // compact XML
	if err != nil {
		return fmt.Errorf("failed to generate XML: %w", err)
	}

	// Отправляем в RabbitMQ
	if err := broker.Send(ctx, xmlData); err != nil {
		return fmt.Errorf("failed to send to RabbitMQ: %w", err)
	}

	return nil
}

// exportToKafka экспортирует в Kafka.
//
// Маршруты (выбираются автоматически по конфигу):
//
//  1. mem_limit_mb > 0  — in-memory pipeline: сжатые пакеты буферизуются в RAM,
//     backpressure не даёт выйти за лимит; нет записи на диск, нет resumability.
//
//  2. packet_kb > 0 | spool_dir != ""  — disk-spool pipeline: каждый пакет
//     сжимается и пишется на диск; sender-горутина читает файлы и шлёт пачками;
//     файлы остаются при падении — можно делать retry вручную.
//
//  3. legacy — один пакет = одно Kafka-сообщение (может превысить message.max.bytes).
func (e *Exporter) exportToKafka(ctx context.Context, dataPacket *packet.DataPacket) error {
	if e.config.Kafka == nil {
		return fmt.Errorf("kafka config is not set")
	}

	cfg := e.config.Kafka

	// ── Spool / in-memory pipeline ─────────────────────────────────────────
	if cfg.PacketKB > 0 || cfg.SpoolDir != "" || cfg.MemLimitMB > 0 {
		return e.exportToKafkaSpool(ctx, dataPacket)
	}

	// ── Legacy: один пакет = одно Kafka-сообщение ─────────────────────────
	broker, err := brokers.New(brokers.Config{
		Type:    "kafka",
		Brokers: cfg.Brokers,
		Topic:   cfg.Topic,
	})
	if err != nil {
		return fmt.Errorf("failed to create Kafka broker: %w", err)
	}
	if err := broker.Connect(ctx); err != nil {
		return fmt.Errorf("failed to connect to Kafka: %w", err)
	}
	defer func() { _ = broker.Close() }()

	// Встраиваем метаданные pipeline (v1.4) если заданы
	if e.pipelineCtx != nil {
		dataPacket.PipelineContext = e.pipelineCtx
	}

	generator := packet.NewGenerator()
	xmlData, err := generator.ToXML(dataPacket, false)
	if err != nil {
		return fmt.Errorf("failed to generate XML: %w", err)
	}

	if err := broker.Send(ctx, xmlData); err != nil {
		return fmt.Errorf("failed to send to Kafka: %w", err)
	}

	return nil
}

// exportToKafkaSpool разбивает DataPacket на части ≤ PacketKB и отправляет
// через KafkaSpoolExporter (writer → spool-файл → sender → Kafka).
func (e *Exporter) exportToKafkaSpool(ctx context.Context, dataPacket *packet.DataPacket) error {
	cfg := e.config.Kafka

	// Разбиваем на части с учётом PacketKB
	partSizeBytes := cfg.PacketKB * 1024
	if partSizeBytes <= 0 {
		partSizeBytes = defaultPacketKB * 1024
	}

	generator := e.newGenerator()
	generator.SetMaxMessageSize(partSizeBytes)
	rows := dataPacket.GetRows()
	parts, err := generator.GenerateReference(dataPacket.Header.TableName, dataPacket.Schema, rows)
	if err != nil {
		return fmt.Errorf("failed to split packets: %w", err)
	}

	// Уникальный ID job'а для изоляции spool-директории
	jobID := dataPacket.Header.MessageID
	if jobID == "" {
		jobID = fmt.Sprintf("job-%d", len(parts))
	}

	exp, err := NewKafkaSpoolExporter(cfg, jobID)
	if err != nil {
		return err
	}
	defer exp.Close()

	// Встраиваем метаданные pipeline (v1.4) во все части если заданы
	if e.pipelineCtx != nil {
		for _, part := range parts {
			part.PipelineContext = e.pipelineCtx
		}
	}

	if exportErr := exp.ExportPackets(ctx, parts); exportErr != nil {
		// Spool-файлы остаются на диске — можно сделать retry вручную
		return fmt.Errorf("kafka spool export failed (spool: %s): %w", exp.SpoolDir(), exportErr)
	}

	// Успех — удаляем временную директорию
	return exp.Cleanup()
}

// exportToXLSX записывает DataPacket в Excel-файл (.xlsx).
// Формат данных тот же TDTP — xlsx.ToXLSX знает о структуре пакета.
func (e *Exporter) exportToXLSX(dataPacket *packet.DataPacket) error {
	if e.config.XLSX == nil {
		return fmt.Errorf("xlsx configuration is not set")
	}
	destination := e.config.XLSX.Destination
	if destination == "" {
		return fmt.Errorf("xlsx.destination is not set")
	}

	// Создаём директорию если не существует
	dir := destination[:max(0, lastSep(destination))]
	if dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("failed to create output directory: %w", err)
		}
	}

	return xlsx.ToXLSX(dataPacket, destination, e.config.XLSX.Sheet)
}

// lastSep возвращает позицию последнего разделителя пути (/ или \).
func lastSep(path string) int {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' || path[i] == '\\' {
			return i
		}
	}
	return 0
}

// getDestination возвращает назначение экспорта в виде строки
func (e *Exporter) getDestination() string {
	switch e.config.Type {
	case "tdtp":
		if e.config.TDTP != nil {
			return e.config.TDTP.Destination
		}
	case "rabbitmq":
		if e.config.RabbitMQ != nil {
			return fmt.Sprintf("%s:%d/%s",
				e.config.RabbitMQ.Host,
				e.config.RabbitMQ.Port,
				e.config.RabbitMQ.Queue)
		}
	case "kafka":
		if e.config.Kafka != nil {
			return fmt.Sprintf("%s/%s",
				e.config.Kafka.Brokers,
				e.config.Kafka.Topic)
		}
	case "xlsx":
		if e.config.XLSX != nil {
			return e.config.XLSX.Destination
		}
	}
	return "unknown"
}

// ValidateConfig проверяет конфигурацию экспортера
func (e *Exporter) ValidateConfig() error {
	if e.config.Type == "" {
		return fmt.Errorf("output type is not set")
	}

	switch e.config.Type {
	case "tdtp":
		if e.config.TDTP == nil {
			return fmt.Errorf("TDTP config is required for TDTP output")
		}
		if e.config.TDTP.Destination == "" {
			return fmt.Errorf("TDTP destination is required")
		}

	case "rabbitmq":
		if e.config.RabbitMQ == nil {
			return fmt.Errorf("RabbitMQ config is required for RabbitMQ output")
		}
		if e.config.RabbitMQ.Host == "" {
			return fmt.Errorf("RabbitMQ host is required")
		}
		if e.config.RabbitMQ.Queue == "" {
			return fmt.Errorf("RabbitMQ queue is required")
		}

	case "kafka":
		if e.config.Kafka == nil {
			return fmt.Errorf("kafka config is required for kafka output")
		}
		if len(e.config.Kafka.Brokers) == 0 {
			return fmt.Errorf("kafka brokers is required")
		}
		if e.config.Kafka.Topic == "" {
			return fmt.Errorf("kafka topic is required")
		}

	case "xlsx":
		if e.config.XLSX == nil {
			return fmt.Errorf("xlsx config is required for xlsx output")
		}
		if e.config.XLSX.Destination == "" {
			return fmt.Errorf("xlsx destination is required")
		}

	default:
		return fmt.Errorf("unsupported output type: %s", e.config.Type)
	}

	return nil
}

// compressDataPacket сжимает данные в DataPacket указанным алгоритмом и уровнем.
func (e *Exporter) compressDataPacket(dataPacket *packet.DataPacket, algo string, level int, columnar bool) error {
	// Materialize rawRows (GenerateReference fast-path) перед сжатием.
	// Без этого Data.Rows пуст и сжатие молча пропускается.
	dataPacket.MaterializeRows()
	if len(dataPacket.Data.Rows) == 0 {
		return nil // Нечего сжимать
	}

	// Раскладка по колонкам — здесь, между материализацией и сжатием, как в
	// compressPacketData (pkg/cli/commands/export.go). EnsureColumnar
	// идемпотентна.
	if columnar {
		packet.EnsureColumnar(dataPacket)
	}

	if algo == "" {
		algo = "zstd"
	}
	if level == 0 {
		if algo == "kanzi" {
			level = 6
		} else {
			level = 3
		}
	}

	// Проверяем минимальный размер для сжатия (1KB)
	totalSize := 0
	rowStrings := make([]string, len(dataPacket.Data.Rows))
	for i, row := range dataPacket.Data.Rows {
		rowStrings[i] = row.Value
		totalSize += len(row.Value)
	}

	// Если данные слишком маленькие, сжатие не выгодно
	if totalSize < 1024 {
		return nil
	}

	compressedData, stats, err := processors.CompressDataForTdtpAlgo(rowStrings, algo, level)
	if err != nil {
		return fmt.Errorf("compression failed: %w", err)
	}

	// Проверяем выгоду от сжатия (должно уменьшиться хотя бы на 10%)
	if stats.CompressedSize >= int(float64(stats.OriginalSize)*0.9) {
		return nil
	}

	// Checksum сжатых байт (xxh3-64) — на CLI ставится безусловно при
	// --compress (pkg/cli/commands/export.go: EnableChecksum: compress,
	// "--hash" давно deprecated ровно потому что это стало автоматическим).
	// Здесь этого шага не было вовсе: compress: true — дефолт в шаблоне
	// конфига, так что без этой строки практически ни один пайплайн не
	// получал даже базовый checksum сжатых данных, не говоря об
	// integrity выше. Не путать два разных механизма: это хеш сжатых
	// байт (проверяет, что декомпрессия дала то же самое), а Integrity
	// выше — xxh3_128 по исходным строкам ДО сжатия (защита от подмены
	// содержимого).
	dataPacket.Data.Checksum = processors.ComputeChecksum([]byte(compressedData))

	// Обновляем DataPacket сжатыми данными, сохраняя compact/tail атрибуты
	// Полем, не литералом целиком: Data к этому моменту может нести Layout
	// (см. EnsureColumnar выше) — присвоить Data{} заново значило бы его
	// потерять и получить на диске сжатый пакет без layout="columns".
	dataPacket.Data.Compression = algo
	dataPacket.Data.Rows = []packet.Row{{Value: compressedData}}

	// Compression is a v1.2 feature — stamp the version (never lowers a
	// higher stamp, e.g. 1.4 from integrity). Same fix as the CLI's
	// compressPacketData, which shipped version="1.0" on compressed files.
	packet.BumpVersion(dataPacket, "1.2")

	return nil
}

// StreamingExportResult представляет результат потокового экспорта
type StreamingExportResult struct {
	OutputType  string
	Destination string
	TotalParts  int
	TotalRows   int
	PartsSent   int
	ErrorsCount int
	Errors      []error
}

// ExportStream выполняет потоковый экспорт данных в RabbitMQ/Kafka
// Используется для больших объемов данных - части генерируются и отправляются по мере чтения из БД
// Не требует загрузки всех данных в память
func (e *Exporter) ExportStream(ctx context.Context, streamResult *StreamingResult, tableName string) (*StreamingExportResult, error) {
	if streamResult == nil {
		return nil, fmt.Errorf("streaming result is nil")
	}

	result := &StreamingExportResult{
		OutputType:  e.config.Type,
		Destination: e.getDestination(),
	}

	switch e.config.Type {
	case "rabbitmq":
		return e.exportStreamToRabbitMQ(ctx, streamResult, tableName)

	case "kafka":
		return e.exportStreamToKafka(ctx, streamResult, tableName)

	case "tdtp":
		// Для файлового экспорта используем batch режим (нужно знать TotalParts заранее)
		return nil, fmt.Errorf("streaming export to TDTP files is not supported, use batch Export() instead")

	default:
		err := fmt.Errorf("unsupported output type for streaming: %s", e.config.Type)
		result.Errors = append(result.Errors, err)
		return result, err
	}
}

// exportStreamToRabbitMQ выполняет потоковый экспорт в RabbitMQ
func (e *Exporter) exportStreamToRabbitMQ(ctx context.Context, streamResult *StreamingResult, tableName string) (*StreamingExportResult, error) {
	if e.config.RabbitMQ == nil {
		return nil, fmt.Errorf("RabbitMQ config is not set")
	}

	cfg := e.config.RabbitMQ

	result := &StreamingExportResult{
		OutputType:  "RabbitMQ",
		Destination: fmt.Sprintf("%s:%d/%s", cfg.Host, cfg.Port, cfg.Queue),
	}

	// Создаем broker
	broker, err := brokers.New(rabbitMQBrokerConfig(cfg))
	if err != nil {
		result.Errors = append(result.Errors, err)
		return result, fmt.Errorf("failed to create RabbitMQ broker: %w", err)
	}

	// Используем общий метод для экспорта
	return e.exportStreamToBroker(ctx, broker, streamResult, tableName, result)
}

// exportStreamToKafka выполняет потоковый экспорт в Kafka
func (e *Exporter) exportStreamToKafka(ctx context.Context, streamResult *StreamingResult, tableName string) (*StreamingExportResult, error) {
	if e.config.Kafka == nil {
		return nil, fmt.Errorf("kafka config is not set")
	}

	cfg := e.config.Kafka

	result := &StreamingExportResult{
		OutputType:  "Kafka",
		Destination: fmt.Sprintf("%s/%s", cfg.Brokers, cfg.Topic),
	}

	// Создаем broker
	broker, err := brokers.New(brokers.Config{
		Type:    "kafka",
		Brokers: cfg.Brokers,
		Topic:   cfg.Topic,
	})
	if err != nil {
		result.Errors = append(result.Errors, err)
		return result, fmt.Errorf("failed to create Kafka broker: %w", err)
	}

	// Используем общий метод для экспорта
	return e.exportStreamToBroker(ctx, broker, streamResult, tableName, result)
}

// exportStreamToBroker выполняет общую логику потокового экспорта в любой broker (RabbitMQ/Kafka)
func (e *Exporter) exportStreamToBroker(ctx context.Context, broker brokers.MessageBroker, streamResult *StreamingResult, tableName string, result *StreamingExportResult) (*StreamingExportResult, error) {
	// Подключаемся к broker
	if err := broker.Connect(ctx); err != nil {
		result.Errors = append(result.Errors, err)
		return result, fmt.Errorf("failed to connect to broker: %w", err)
	}
	defer func() { _ = broker.Close() }()

	// Создаем streaming generator
	streamGen := packet.NewStreamingGenerator()

	// Размер части по конфигу выхода, а не по умолчанию.
	//
	// Без этого packet_kb действовал только на spool-пути, а сюда приходит
	// каждый Kafka-пайплайн без fallback (processor.go: isBrokerStreaming) —
	// то есть основной маршрут данных. Генератор оставался с
	// DefaultMaxMessageSize (~1.9 МБ XML), и настройка, поставленная ровно
	// затем, чтобы уложиться в лимит брокера, молча не работала.
	if partSize := e.streamPartSizeBytes(); partSize > 0 {
		streamGen.SetPartSize(partSize)
	}

	// Генерируем части в потоковом режиме
	partsChan, summaryChan := streamGen.GeneratePartsStream(
		ctx,
		streamResult.RowsChan,
		streamResult.Schema,
		tableName,
		packet.TypeReference,
	)

	// Обрабатываем части по мере их генерации
	for part := range partsChan {
		if part.Error != nil {
			result.Errors = append(result.Errors, part.Error)
			result.ErrorsCount++
			continue
		}

		// Применяем процессоры маскирования/нормализации/валидации к каждой части
		if err := e.applyPreExport(ctx, part.Packet); err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("pre-export processor failed for part %d: %w", part.PartNum, err))
			result.ErrorsCount++
			continue
		}

		// Генерируем XML из пакета
		generator := packet.NewGenerator()
		xmlData, err := generator.ToXML(part.Packet, false) // compact XML
		if err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("failed to generate XML for part %d: %w", part.PartNum, err))
			result.ErrorsCount++
			continue
		}

		// Отправляем в broker
		if err := broker.Send(ctx, xmlData); err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("failed to send part %d to broker: %w", part.PartNum, err))
			result.ErrorsCount++
			continue
		}

		result.PartsSent++
	}

	// Проверяем ошибки из канала ErrorChan
	select {
	case err := <-streamResult.ErrorChan:
		if err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("streaming error: %w", err))
			result.ErrorsCount++
		}
	default:
		// Нет ошибок
	}

	// Получаем итоговую информацию
	// Безопасное чтение: если канал закрыт без записи (ctx.Done или ошибка), ok будет false
	summary, ok := <-summaryChan
	if ok {
		result.TotalParts = summary.TotalParts
		result.TotalRows = summary.TotalRows
	} else {
		// summaryChan закрыт без отправки summary (ошибка или отмена контекста)
		// TotalParts и TotalRows остаются 0 или частично заполненными
		result.Errors = append(result.Errors, fmt.Errorf("streaming summary not received (likely context canceled or generator error)"))
		result.ErrorsCount++
	}

	// Если были ошибки при отправке частей, возвращаем ошибку.
	//
	// Причины перечисляются, а не сворачиваются в счётчик. Раньше отсюда
	// уходило "streaming export completed with N errors", и всё, что собрано в
	// result.Errors через %w, до пользователя не доезжало вовсе: отказ Kafka по
	// размеру сообщения выглядел безымянным сбоем, а разбирать его приходилось
	// по логам брокера.
	//
	// Первая ошибка оборачивается через %w — по ней работает errors.Is выше
	// (isMercuryDegraded и подобные); остальные дописываются текстом.
	if result.ErrorsCount > 0 {
		return result, fmt.Errorf("streaming export failed on %d of %d part(s): %w%s",
			result.ErrorsCount, result.PartsSent+result.ErrorsCount,
			result.Errors[0], formatExtraErrors(result.Errors[1:]))
	}

	return result, nil
}

// formatExtraErrors дописывает ошибки со второй и далее.
//
// Первая уходит через %w, чтобы errors.Is продолжал работать; остальные
// добавляются текстом — потерять их означало бы вернуться к счётчику, из-за
// которого причина отказа не доезжала до пользователя.
func formatExtraErrors(errs []error) string {
	if len(errs) == 0 {
		return ""
	}

	var b strings.Builder
	for i, err := range errs {
		fmt.Fprintf(&b, "\n  error %d: %v", i+2, err)
	}

	return b.String()
}

// streamPartSizeBytes возвращает размер части для потокового экспорта в
// брокер, 0 — оставить дефолт генератора.
//
// Kafka отвергает produce-запрос по message.max.bytes, поэтому размер части
// там не вопрос вкуса: часть по умолчанию (~1.9 МБ XML) не влезает в
// брокерский дефолт 1 МБ, если данные не сжались. packet_kb существует ровно
// для этого, и до сих пор действовал только на spool-пути — сюда, на путь
// каждого пайплайна без fallback, он не доходил.
//
// Для RabbitMQ настройки нет, поэтому там остаётся дефолт: у него нет
// сопоставимого предела на сообщение, и подменять его размером из чужой
// секции конфига было бы догадкой.
func (e *Exporter) streamPartSizeBytes() int {
	if e.config.Kafka == nil || e.config.Kafka.PacketKB <= 0 {
		return 0
	}

	return e.config.Kafka.PacketKB * 1024
}
