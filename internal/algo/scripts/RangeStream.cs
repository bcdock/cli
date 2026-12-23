using System;
using System.IO;
using System.Net.Http;
using System.Net.Http.Headers;
// Read-only seekable stream over an https file, 1 MB per range request.
public class BcDockRangeStream : Stream {
    static readonly HttpClient http = new HttpClient();
    readonly string url; readonly long length; long pos; byte[] block; long blockAt = -1; const int Size = 1 << 20;
    public long Fetched;
    public BcDockRangeStream(string url) {
        this.url = url;
        using (var r = http.Send(new HttpRequestMessage(HttpMethod.Head, url))) { r.EnsureSuccessStatusCode(); length = r.Content.Headers.ContentLength.Value; }
    }
    public override int Read(byte[] buffer, int offset, int count) {
        if (pos >= length) return 0;
        long at = pos / Size * Size;
        if (at != blockAt) {
            var m = new HttpRequestMessage(HttpMethod.Get, url);
            m.Headers.Range = new RangeHeaderValue(at, Math.Min(at + Size, length) - 1);
            using (var r = http.Send(m)) {
                if ((int)r.StatusCode != 206) throw new IOException("range request answered " + (int)r.StatusCode);
                using (var ms = new MemoryStream()) { r.Content.ReadAsStream().CopyTo(ms); block = ms.ToArray(); }
            }
            blockAt = at; Fetched += block.Length;
        }
        int from = (int)(pos - blockAt), n = Math.Min(count, block.Length - from);
        Array.Copy(block, from, buffer, offset, n); pos += n; return n;
    }
    public override long Seek(long o, SeekOrigin w) { pos = w == SeekOrigin.Begin ? o : w == SeekOrigin.Current ? pos + o : length + o; return pos; }
    public override bool CanRead => true; public override bool CanSeek => true; public override bool CanWrite => false;
    public override long Length => length; public override long Position { get => pos; set => pos = value; }
    public override void Flush() {} public override void SetLength(long v) => throw new NotSupportedException();
    public override void Write(byte[] b, int o, int c) => throw new NotSupportedException();
}
