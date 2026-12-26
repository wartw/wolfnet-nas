"""S3 server with the AWS SDK, cloud sync and versioned backup through rclone/restic to that same server."""
import sys, os, boto3, botocore
from botocore.config import Config
from nasapi import *
VOL = "volume1"
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
if "s3data" not in [s["name"] for s in n("shares")]:
    n("shares", {"create": True, "name": "s3data", "volume": VOL, "perms": {"g:family": "rw"}, "nfs": []})
    n("shares", {"create": True, "name": "work", "volume": VOL, "perms": {"u:bob": "rw"}, "nfs": []})
n("s3", {"enabled": True, "share": "s3data", "port": 7070, "region": "us-east-1", "domain": "", "tls": False})
for x in n("s3")["conf"]["keys"]: n("s3/keys/" + x["access"], method="DELETE")
k = n("s3/keys", {"user": "bob", "role": "userplus"}); e = n("s3/keys", {"user": "eve", "role": "user"})
def cl(k, sec=None): return boto3.client("s3", endpoint_url="http://127.0.0.1:7070", aws_access_key_id=k["access"], aws_secret_access_key=sec or k["secret"], region_name="us-east-1", config=Config(signature_version="s3v4", s3={"addressing_style": "path"}, proxies={}, retries={"max_attempts": 1}))
def err(f):
    try: f(); return "none"
    except botocore.exceptions.ClientError as x: return x.response["Error"]["Code"]
s, z = cl(k), cl(e)
b = "bk%d" % (time.time() % 1e6)
s.create_bucket(Bucket=b); check("create bucket", b in [x["Name"] for x in s.list_buckets()["Buckets"]])
s.put_object(Bucket=b, Key="dir/hello.txt", Body=b"hello s3", Metadata={"tag": "1"})
r = s.get_object(Bucket=b, Key="dir/hello.txt"); check("get object", r["Body"].read() == b"hello s3" and r["Metadata"] == {"tag": "1"})
check("range read", s.get_object(Bucket=b, Key="dir/hello.txt", Range="bytes=6-7")["Body"].read() == b"s3")
big = os.urandom(6 << 20)
u = s.create_multipart_upload(Bucket=b, Key="big.bin")["UploadId"]
ps = [{"PartNumber": i + 1, "ETag": s.upload_part(Bucket=b, Key="big.bin", UploadId=u, PartNumber=i + 1, Body=p)["ETag"]} for i, p in enumerate([big[:5 << 20], big[5 << 20:]])]
s.complete_multipart_upload(Bucket=b, Key="big.bin", UploadId=u, MultipartUpload={"Parts": ps})
check("multipart upload", s.get_object(Bucket=b, Key="big.bin")["Body"].read() == big)
url = s.generate_presigned_url("get_object", Params={"Bucket": b, "Key": "dir/hello.txt"}, ExpiresIn=60)
check("presigned URL", NAS().o.open(url).read() == b"hello s3")
check("other key refused", err(lambda: z.get_object(Bucket=b, Key="dir/hello.txt")) == "AccessDenied")
check("wrong secret refused", err(lambda: cl(k, "x" * 40).list_buckets()) == "SignatureDoesNotMatch")
s.put_bucket_versioning(Bucket=b, VersioningConfiguration={"Status": "Enabled"})
s.put_object(Bucket=b, Key="v.txt", Body=b"1"); s.put_object(Bucket=b, Key="v.txt", Body=b"2")
check("bucket versioning", len(s.list_object_versions(Bucket=b, Prefix="v.txt").get("Versions", [])) == 2)
s.delete_objects(Bucket=b, Delete={"Objects": [{"Key": "big.bin"}]}); check("bulk delete", "big.bin" not in str(s.list_objects_v2(Bucket=b).get("Contents")))
bob = NAS(); bob("login", {"name": "bob", "password": "bob-pass-123"})
check("same file in the file manager", bob.raw("GET", f"/api/files/get?path=/s3data/{b}/dir/hello.txt")[1] == b"hello s3")
bob.raw("PUT", f"/api/files/put?path=/s3data/{b}/fromweb.txt", b"web"); check("web upload visible in S3", s.get_object(Bucket=b, Key="fromweb.txt")["Body"].read() == b"web")
check("NAS lists the bucket", any(x["name"] == b and x["owner"] == k["access"] for x in n("s3")["buckets"]), n("s3"))

# ---- cloud sync and backup ----
bob.raw("PUT", "/api/files/put?path=/work/one.txt", b"first"); bob.raw("PUT", "/api/files/put?path=/work/del.txt", b"bye")
for t in n("tasks"): n("tasks/" + t["id"], method="DELETE")
n("remotes", {"type": "s3", "name": "self", "params": {"provider": "Other", "endpoint": "http://127.0.0.1:7070", "region": "us-east-1", "access_key_id": k["access"], "secret_access_key": k["secret"]}})
rem = n("remotes")["remotes"][-1]; check("secrets are not sent back", "secret_access_key" not in rem["params"])
check("remote browse", b in str(n(f"remotes/{rem['id']}/ls?path=")))
sch = {"every": "manual", "hour": 0, "min": 0}
n("tasks", {"type": "sync", "name": "up", "enabled": True, "schedule": sch, "shares": ["work"], "remote": rem["id"], "path": b + "/sync", "dir": "up", "mode": "sync"})
n("tasks", {"type": "backup", "name": "ver", "enabled": True, "schedule": sch, "shares": ["work"], "remote": rem["id"], "path": b + "/restic", "keep": 2})
ts = {t["name"]: t["id"] for t in n("tasks")}
n.job(n(f"tasks/{ts['up']}/run", {})); check("cloud sync", s.get_object(Bucket=b, Key="sync/one.txt")["Body"].read() == b"first")
n.job(n(f"tasks/{ts['ver']}/run", {}))
bob.raw("PUT", "/api/files/put?overwrite=1&path=/work/one.txt", b"second"); n.job(n(f"tasks/{ts['ver']}/run", {}))
v = n(f"tasks/{ts['ver']}/versions"); check("two backup versions", len(v) == 2, v)
n.job(n(f"tasks/{ts['ver']}/restore", {"version": v[-1]["id"], "share": "work"}))
d = next(x["path"] for x in bob("files/list?path=/work")["entries"] if x["name"].startswith("還原"))
check("old version restored beside live data", bob.raw("GET", "/api/files/get?path=" + urllib.parse.quote(d + "/volume1/work/one.txt"))[1] == b"first" and bob.raw("GET", "/api/files/get?path=/work/one.txt")[1] == b"second")
bob("files/op", {"op": "delete", "paths": [x["path"] for x in bob("files/list?path=/work")["entries"]]})
x = n.job(n(f"tasks/{ts['up']}/run", {}), ok=False); check("empty source does not wipe the cloud copy", x["state"] == "failed" and s.head_object(Bucket=b, Key="sync/one.txt"), x)
print("failures:", check.bad); sys.exit(check.bad > 0)
