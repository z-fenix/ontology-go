package indexer

import (
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestBucketAddress(t *testing.T) {
	conn := spec.Connector{Kind: "s3_parquet", Bucket: "lake", Region: "eu-west-1"}
	s3, err := bucketAddress("https://KEY:se%2Fcret@s3.example.com:9000", conn)
	if err != nil || s3.Endpoint != "https://s3.example.com:9000" || s3.Bucket != "lake" || s3.Region != "eu-west-1" ||
		s3.AccessKeyID != "KEY" || s3.SecretAccessKey != "se/cret" || !s3.PathStyle {
		t.Errorf("defaults of the connector: %+v, %v", s3, err)
	}
	s3, err = bucketAddress("https://KEY:secret@s3.example.com/own?region=us-east-2&pathStyle=false", conn)
	if err != nil || s3.Bucket != "own" || s3.Region != "us-east-2" || s3.PathStyle {
		t.Errorf("own bucket: %+v, %v", s3, err)
	}
	for _, address := range []string{"", "lake", "s3://KEY:secret@lake", "https://s3.example.com/lake", "https://KEY@s3.example.com/lake"} {
		if _, err := bucketAddress(address, conn); err != ErrInvalidAddress {
			t.Errorf("%q: %v, want ErrInvalidAddress", address, err)
		}
	}
}
