package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/adapters/base"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/sync"
)

// SyncOptions holds options for incremental sync operations
type SyncOptions struct {
	TableName      string
	OutputFile     string
	TrackingField  string
	CheckpointFile string
	BatchSize      int
	Fields         []string // Column projection; tracking field is always included automatically
	ProcessorMgr   ProcessorManager

	// Quiet replaces the running commentary with one result line:
	// "<table>  <n> rows  <elapsed>". Everything it drops -- the table name,
	// the tracking field, the checkpoint path -- is already on the command
	// line that invoked this.
	Quiet  bool
	Output io.Writer // nil preserves v1 stdout progress
	Rows   *int64    // optional result count for structured CLI output

	// BrokerCfg sends the result to a queue instead of writing files.
	//
	// Incremental sync tracked a checkpoint but could only write to disk;
	// export could only send. Wanting both meant keeping the watermark
	// outside the tool and building the --where clause by hand.
	//
	// nil keeps the file output, which is what every existing caller gets.
	BrokerCfg *BrokerConfig

	// Broker send options, ignored unless BrokerCfg is set.
	Compress      bool
	CompressLevel int
	CompressAlgo  string
	Encrypt       bool
	EncryptLegacy bool
	MercuryURL    string
}

// IncrementalSync performs incremental synchronization of a table
func IncrementalSync(ctx context.Context, config *adapters.Config, opts SyncOptions) error {
	started := time.Now()
	output := opts.Output
	if output == nil {
		output = os.Stdout
	}

	// say prints the running commentary; --quiet drops all of it. Everything it
	// says — the table, the tracking field, the checkpoint path — is already on
	// the command line that invoked this.
	say := func(format string, a ...any) {
		if !opts.Quiet {
			_, _ = fmt.Fprintf(output, format, a...)
		}
	}

	// result is the one line --quiet leaves behind. Rows and elapsed are the
	// only facts a captured run cannot reconstruct from its own arguments.
	result := func(rows int64) {
		if opts.Rows != nil {
			*opts.Rows = rows
		}
		if opts.Quiet {
			reportQuietRowsTo(output, opts.TableName, rows, time.Since(started))
		}
	}

	say("Starting incremental sync for table '%s'...\n", opts.TableName)
	say("Tracking field: %s\n", opts.TrackingField)
	say("Checkpoint file: %s\n", opts.CheckpointFile)

	// Initialize state manager
	stateMgr, err := sync.NewStateManager(opts.CheckpointFile, true)
	if err != nil {
		return fmt.Errorf("failed to initialize state manager: %w", err)
	}

	// Get last sync state
	state := stateMgr.GetState(opts.TableName)
	var lastSyncValue string
	if state.LastSyncValue != "" {
		lastSyncValue = state.LastSyncValue
		say("Last sync: %s (value: %s)\n",
			state.LastSyncTime.Format("2006-01-02 15:04:05"),
			lastSyncValue)
	} else {
		say("First sync - will export all records\n")
	}

	// Build TDTQL query for incremental sync
	query := buildIncrementalQuery(opts.TrackingField, lastSyncValue, opts.BatchSize)

	// Apply column projection if requested, auto-including the tracking field
	if len(opts.Fields) > 0 {
		fields := opts.Fields
		hasTracking := false
		for _, f := range fields {
			if strings.EqualFold(f, opts.TrackingField) {
				hasTracking = true
				break
			}
		}
		if !hasTracking {
			fields = append(fields, opts.TrackingField)
		}
		if query == nil {
			query = packet.NewQuery()
		}
		query.Fields = fields
	}

	// Create adapter
	adapter, err := adapters.New(ctx, *config)
	if err != nil {
		return fmt.Errorf("failed to create adapter: %w", err)
	}
	defer func() { _ = adapter.Close(ctx) }()
	defer reportParseFailures(os.Stderr, adapter)

	say("Exporting incremental changes...\n")

	// The checkpoint is read back from the exported rows, so the tracking field
	// stays in the packet even when it is an identity column.
	ctx = base.WithKeptField(ctx, opts.TrackingField)

	// Export with incremental query
	var packets []*packet.DataPacket
	if query != nil {
		packets, err = adapter.ExportTableWithQuery(ctx, opts.TableName, query, "tdtpcli", "")
	} else {
		packets, err = adapter.ExportTable(ctx, opts.TableName)
	}

	if err != nil {
		// Update state with error
		if stateErr := stateMgr.UpdateStateWithError(opts.TableName, err); stateErr != nil {
			_, _ = fmt.Fprintf(output, "⚠ Warning: failed to save error state: %v\n", stateErr)
		}
		return fmt.Errorf("export failed: %w", err)
	}

	if len(packets) == 0 {
		say("✓ No new changes to sync\n")
		result(0)
		return nil
	}

	say("✓ Exported %d packet(s)\n", len(packets))

	// Count total rows
	totalRows := int64(0)
	for _, pkt := range packets {
		totalRows += int64(len(pkt.Data.Rows))
	}
	say("✓ Total rows: %d\n", totalRows)

	// "Nothing new" arrives as one empty packet, not as zero packets, so the
	// len(packets) check above does not catch it. Without this the run failed
	// with "no valid tracking field values found" — an error for the ordinary
	// case of a table that simply has not changed since the last sync.
	if totalRows == 0 {
		say("✓ No new changes to sync\n")
		result(0)
		return nil
	}

	// Apply data processors if configured
	if opts.ProcessorMgr != nil && opts.ProcessorMgr.HasProcessors() {
		say("Applying data processors...\n")
		for _, pkt := range packets {
			if err := opts.ProcessorMgr.ProcessPacket(ctx, pkt); err != nil {
				return fmt.Errorf("processor failed: %w", err)
			}
		}
		say("✓ Data processors applied\n")
	}

	// Extract new last sync value from the data
	newLastSyncValue, err := extractLastSyncValue(packets, opts.TrackingField)
	if err != nil {
		return fmt.Errorf("failed to extract last sync value: %w", err)
	}

	// Send to a broker instead of writing files, when one is configured.
	//
	// Placed before the checkpoint update deliberately: the watermark must not
	// advance unless the data actually left. A checkpoint moved past rows that
	// were never delivered loses them permanently — the next run starts after
	// them and nothing ever goes back.
	if opts.BrokerCfg != nil {
		if err := syncToBroker(ctx, packets, opts); err != nil {
			// State records the failure so the next run can see it; the
			// checkpoint itself stays where it was.
			if stateErr := stateMgr.UpdateStateWithError(opts.TableName, err); stateErr != nil {
				_, _ = fmt.Fprintf(output, "⚠ Warning: failed to save error state: %v\n", stateErr)
			}
			return err
		}

		if err := stateMgr.UpdateState(opts.TableName, newLastSyncValue, totalRows); err != nil {
			_, _ = fmt.Fprintf(output, "⚠ Warning: failed to update sync state: %v\n", err)
		} else {
			say("✓ Checkpoint updated: %s\n", newLastSyncValue)
		}

		say("✓ Incremental sync complete!\n")
		say("  Records synced: %d\n", totalRows)
		result(totalRows)

		return nil
	}

	// Write packets to file(s)
	outputFile := opts.OutputFile
	if outputFile == "" {
		// Generate default filename with timestamp
		timestamp := time.Now().Format("20060102_150405")
		outputFile = fmt.Sprintf("%s_sync_%s.xml", opts.TableName, timestamp)
	}

	if len(packets) == 1 {
		// Single file
		if err := writePacketToFile(packets[0], outputFile); err != nil {
			return err
		}
		say("✓ Written to: %s\n", outputFile)
	} else {
		// Multiple files (packets)
		for i, pkt := range packets {
			filename := generatePacketFilename(outputFile, i+1, len(packets))
			if err := writePacketToFile(pkt, filename); err != nil {
				return err
			}
			say("✓ Written packet %d/%d to: %s\n", i+1, len(packets), filename)
		}
	}

	// Update sync state with new last value
	if err := stateMgr.UpdateState(opts.TableName, newLastSyncValue, totalRows); err != nil {
		_, _ = fmt.Fprintf(output, "⚠ Warning: failed to update sync state: %v\n", err)
	} else {
		say("✓ Checkpoint updated: %s\n", newLastSyncValue)
	}

	say("✓ Incremental sync complete!\n")
	say("  Records synced: %d\n", totalRows)
	say("  New checkpoint: %s\n", newLastSyncValue)
	result(totalRows)

	return nil
}

// buildIncrementalQuery builds TDTQL query for incremental sync
func buildIncrementalQuery(trackingField, lastSyncValue string, batchSize int) *packet.Query {
	query := packet.NewQuery()

	// Build filter for incremental sync
	if lastSyncValue != "" {
		// Create filter: tracking_field > last_sync_value
		//
		// "gt", not ">": TDTQL's operator vocabulary is spelled out in words
		// (see tdtql.Filter and tdtql/sql_generator.go), and neither the
		// in-memory evaluator nor the SQL generator recognises the symbol.
		// A ">" here failed every run after the first with
		// "unknown operator: >" — the first run has no watermark and so
		// builds no filter at all, which is why it went unnoticed.
		filter := packet.Filter{
			Field:    trackingField,
			Operator: "gt",
			Value:    lastSyncValue,
		}

		query.Filters = &packet.Filters{
			And: &packet.LogicalGroup{
				Filters: []packet.Filter{filter},
			},
		}
	}

	// Add ORDER BY to ensure we get records in tracking field order
	query.OrderBy = &packet.OrderBy{
		Field:     trackingField,
		Direction: "ASC",
	}

	// Add LIMIT if batch size specified
	if batchSize > 0 {
		query.Limit = batchSize
	}

	return query
}

// extractLastSyncValue extracts the maximum value of tracking field from packets
func extractLastSyncValue(packets []*packet.DataPacket, trackingField string) (string, error) {
	if len(packets) == 0 {
		return "", fmt.Errorf("no packets to extract value from")
	}

	var maxValue string

	for _, pkt := range packets {
		// Find tracking field index in schema
		fieldIndex := -1
		for i, field := range pkt.Schema.Fields {
			if field.Name == trackingField {
				fieldIndex = i
				break
			}
		}

		if fieldIndex == -1 {
			return "", fmt.Errorf("tracking field '%s' not found in schema", trackingField)
		}

		// Find max value in this packet
		parser := packet.NewParser()
		for _, row := range pkt.Data.Rows {
			values := parser.GetRowValues(row)
			if fieldIndex < len(values) {
				value := values[fieldIndex]
				if maxValue == "" || trackingGreater(value, maxValue) {
					maxValue = value
				}
			}
		}
	}

	if maxValue == "" {
		return "", fmt.Errorf("no valid tracking field values found")
	}

	return maxValue, nil
}

// trackingGreater reports whether a is a later watermark than b.
//
// Plain string comparison is wrong for the most common tracking field there
// is — an auto-increment key. Lexically "9" > "25", so a table whose id
// crossed a digit boundary parked its watermark at the highest *first digit*
// and every later row was skipped for good. It only looked correct in tests
// because every id there had the same width.
//
// Integers are compared as integers; anything that parses as an RFC 3339
// timestamp is compared as a time, which keeps the comparison right if the
// values ever carry fractional seconds (".5Z" sorts before "Z" lexically, so
// a mixed column would otherwise pick the wrong maximum). Everything else
// falls back to string order, which is what a textual version or ULID wants.
func trackingGreater(a, b string) bool {
	if ai, err := strconv.ParseInt(a, 10, 64); err == nil {
		if bi, err := strconv.ParseInt(b, 10, 64); err == nil {
			return ai > bi
		}
	}
	if at, err := time.Parse(time.RFC3339, a); err == nil {
		if bt, err := time.Parse(time.RFC3339, b); err == nil {
			return at.After(bt)
		}
	}
	return a > b
}

// syncToBroker sends the incremental packets through the same path as
// --export-broker, rather than a second one written for sync.
//
// Compression, v1.4 integrity and both encryption formats live in
// sendPacketsToBroker; duplicating them here would give two implementations
// that drift the moment either changes.
func syncToBroker(ctx context.Context, packets []*packet.DataPacket, opts SyncOptions) error {
	broker, err := createBroker(opts.BrokerCfg)
	if err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	defer func() { _ = broker.Close() }()

	if !opts.Quiet {
		output := opts.Output
		if output == nil {
			output = os.Stdout
		}
		_, _ = fmt.Fprintf(output, "Sending %d packet(s) to %s queue %q...\n",
			len(packets), opts.BrokerCfg.Type, opts.BrokerCfg.Queue)
	}

	return sendPacketsToBroker(ctx, broker, packets, brokerSendOptions{
		TableName:     opts.TableName,
		Compress:      opts.Compress,
		CompressLevel: opts.CompressLevel,
		CompressAlgo:  opts.CompressAlgo,
		Encrypt:       opts.Encrypt,
		EncryptLegacy: opts.EncryptLegacy,
		MercuryURL:    opts.MercuryURL,
		Quiet:         opts.Quiet,
	})
}
