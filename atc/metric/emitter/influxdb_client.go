package emitter

import (
	"github.com/influxdata/influxdb-client-go/v2/api"
)

// This is a subset of the github.com/influxdata/influxdb-client-go/v2/client.Client interface whose sole purpose is
// to allow counterfeiter to generate a fake implementation.
// counterfeiter is not able to resolve github.com/influxdata/influxdb-client-go/v2/client.Client, possibly due to
// the v2 in the package name.

// Client is a client interface for writing points to the database.
//
//counterfeiter:generate . InfluxDBClient
type InfluxDBClient interface {
	// WriteAPIBlocking returns the synchronous, blocking, Write client.
	// Ensures using a single WriteAPIBlocking instance for each org/bucket pair.
	WriteAPIBlocking(org, bucket string) api.WriteAPIBlocking

	// Close releases any resources a Client may be using.
	Close()
}
