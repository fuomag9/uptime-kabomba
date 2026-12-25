package jobs

import (
	"log"
	"time"

	"gorm.io/gorm"
)

// StatsAggregator aggregates heartbeat data into hourly and daily statistics
type StatsAggregator struct {
	db *gorm.DB
}

// NewStatsAggregator creates a new statistics aggregator
func NewStatsAggregator(db *gorm.DB) *StatsAggregator {
	return &StatsAggregator{db: db}
}

// AggregateHourly aggregates heartbeat data into hourly statistics
func (a *StatsAggregator) AggregateHourly() error {
	log.Println("Starting hourly statistics aggregation...")

	now := time.Now().UTC()
	hourStart := now.Add(-1 * time.Hour).Truncate(time.Hour)
	hourEnd := hourStart.Add(time.Hour)

	if err := a.aggregateRange("stat_hourly", hourStart, hourEnd); err != nil {
		log.Printf("Failed to aggregate hourly stats: %v", err)
		return err
	}

	log.Println("Hourly statistics aggregation completed")
	return nil
}

// AggregateDaily aggregates heartbeat data into daily statistics
func (a *StatsAggregator) AggregateDaily() error {
	log.Println("Starting daily statistics aggregation...")

	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	dayStart := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	if err := a.aggregateRange("stat_daily", dayStart, dayEnd); err != nil {
		log.Printf("Failed to aggregate daily stats: %v", err)
		return err
	}

	log.Println("Daily statistics aggregation completed")
	return nil
}

// aggregateRange performs a single set-based upsert into stat_hourly or stat_daily.
// Only status IN (0, 1) count toward uptime, and only UP heartbeats (status = 1)
// contribute to latency (ping_min, ping_max, ping_avg).
func (a *StatsAggregator) aggregateRange(table string, windowStart, windowEnd time.Time) error {
	query := `
		INSERT INTO ` + table + ` (monitor_id, timestamp, ping_min, ping_max, ping_avg, up_count, down_count, uptime_percentage)
		SELECT
			monitor_id,
			?,
			COALESCE(MIN(CASE WHEN status = 1 THEN ping END), 0),
			COALESCE(MAX(CASE WHEN status = 1 THEN ping END), 0),
			COALESCE(AVG(CASE WHEN status = 1 THEN ping END), 0),
			SUM(CASE WHEN status = 1 THEN 1 ELSE 0 END),
			SUM(CASE WHEN status = 0 THEN 1 ELSE 0 END),
			CASE
				WHEN SUM(CASE WHEN status IN (0, 1) THEN 1 ELSE 0 END) > 0
				THEN (SUM(CASE WHEN status = 1 THEN 1 ELSE 0 END)::double precision / SUM(CASE WHEN status IN (0, 1) THEN 1 ELSE 0 END)) * 100
				ELSE 0
			END
		FROM heartbeats
		WHERE time >= ? AND time < ?
		GROUP BY monitor_id
		HAVING SUM(CASE WHEN status IN (0, 1) THEN 1 ELSE 0 END) > 0
		ON CONFLICT (monitor_id, timestamp) DO UPDATE SET
			ping_min = EXCLUDED.ping_min,
			ping_max = EXCLUDED.ping_max,
			ping_avg = EXCLUDED.ping_avg,
			up_count = EXCLUDED.up_count,
			down_count = EXCLUDED.down_count,
			uptime_percentage = EXCLUDED.uptime_percentage
	`

	return a.db.Exec(query, windowStart, windowStart, windowEnd).Error
}
