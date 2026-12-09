package service

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

const (
	// textEncodingSampleSize is the prefix scanned to guess a text file's
	// charset. 64 KiB is enough to tell UTF-8 from GBK for typical exports.
	textEncodingSampleSize = 64 << 10
	// textReaderBufferSize is the read buffer for the returned bufio.Reader.
	textReaderBufferSize = 64 << 10
)

// openTextReader opens filePath and returns a line reader that always yields
// UTF-8, plus a cleanup function. Callers must invoke cleanup when done.
//
// Bio/statistics exports produced on Windows (Excel "CSV", R/Python scripts
// without encoding=, some legacy tools) are frequently GBK/GB18030 encoded.
// Reading those bytes as UTF-8 produces mojibake, and encoding them into the
// JSON response replaces every invalid byte with U+FFFD ("����"). So the file
// prefix is sniffed and, when it is not UTF-8, transcoded on the fly.
func openTextReader(filePath string) (*bufio.Reader, func() error, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, nil, err
	}

	enc := detectTextEncoding(file)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return nil, nil, err
	}

	if enc == nil {
		return bufio.NewReaderSize(file, textReaderBufferSize), file.Close, nil
	}
	decoded := transform.NewReader(file, enc.NewDecoder())
	return bufio.NewReaderSize(decoded, textReaderBufferSize), file.Close, nil
}

// detectTextEncoding inspects the file prefix and returns the encoding that
// should be used to decode it, or nil when the bytes are already UTF-8.
// It leaves the file position wherever the sample read ended; callers rewind.
func detectTextEncoding(file *os.File) encoding.Encoding {
	sample := make([]byte, textEncodingSampleSize)
	n, err := io.ReadFull(file, sample)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil
	}
	sample = sample[:n]
	if len(sample) == 0 {
		return nil
	}

	switch {
	case bytes.HasPrefix(sample, []byte{0xEF, 0xBB, 0xBF}):
		// UTF-8 with BOM: the BOM is stripped from the first line/field later.
		return nil
	case bytes.HasPrefix(sample, []byte{0xFF, 0xFE}):
		return unicode.UTF16(unicode.LittleEndian, unicode.UseBOM)
	case bytes.HasPrefix(sample, []byte{0xFE, 0xFF}):
		return unicode.UTF16(unicode.BigEndian, unicode.UseBOM)
	}

	if validUTF8Prefix(sample) {
		return nil
	}
	// Not UTF-8. Only transcode when the sample still looks like text: arbitrary
	// binary would otherwise be decoded into "plausible" runes and slip past the
	// binary sniff in ReadFileContent.
	if !looksLikeTextBytes(sample) {
		return nil
	}
	return simplifiedchinese.GB18030
}

// validUTF8Prefix reports whether sample is valid UTF-8, tolerating an
// incomplete multi-byte rune at the end (the sample is a truncated prefix).
func validUTF8Prefix(sample []byte) bool {
	if utf8.Valid(sample) {
		return true
	}
	for i := 1; i <= utf8.UTFMax-1 && i < len(sample); i++ {
		if utf8.Valid(sample[:len(sample)-i]) {
			return true
		}
	}
	return false
}

// looksLikeTextBytes approximates the binary sniff used on decoded content:
// no NUL bytes and few control characters. Bytes >= 0x80 are expected here
// (they are what triggered the charset sniff in the first place).
func looksLikeTextBytes(sample []byte) bool {
	if bytes.IndexByte(sample, 0) >= 0 {
		return false
	}
	control := 0
	for _, b := range sample {
		if b < 0x09 || (b > 0x0d && b < 0x20) {
			control++
		}
	}
	return control*100/len(sample) <= 5
}
