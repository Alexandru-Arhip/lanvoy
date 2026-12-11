package record

// MigrateFrom lets tests apply migrations from a file system of their own.
var MigrateFrom = migrate

// Embedded holds the migrations Lanvoy ships, for tests that apply some.
var Embedded = embedded
