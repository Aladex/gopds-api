# ISO 639-2 code list

`ISO-639-2_utf-8.txt` is the ISO 639-2 code list as published by the Library of
Congress, the ISO 639-2 Registration Authority, kept byte for byte:

- URL: https://www.loc.gov/standards/iso639-2/ISO-639-2_utf-8.txt
- Retrieved: 2026-12-05
- sha256: `42b71885e4dc885559fda5ad059fd81838cf4782cedb5fd08cc3431f7d067371`
- Format: one language per line, `bibliographic|terminology|alpha-2|English|French`,
  UTF-8 with a byte order mark and CRLF line ends. The terminology field is empty
  when it equals the bibliographic code.

The Library of Congress publishes its standards code lists for free use.

The converter embeds the file (`lang.go`) to map `dc:language` to the two-letter
code FB2 expects; `TestISO639Table` checks the embedded bytes against the sha256
above. To update, download the file again, replace it unchanged and record the
new sha256 here and in `iso6392SHA256`.
