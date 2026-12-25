# Points apt at archive.debian.org when the image's Debian release is no longer on the mirrors.
. /etc/os-release 2>/dev/null || exit 0
[ -n "${VERSION_CODENAME:-}" ] || VERSION_CODENAME=$(echo "${VERSION:-}" | sed -n 's/.*(\(.*\)).*/\1/p')
case "${VERSION_CODENAME:-}" in
  jessie|stretch|buster|bullseye) ;;
  *) exit 0 ;;
esac
for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.list; do
  [ -f "$f" ] || continue
  sed -i -E 's#https?://(deb|security|httpredir)\.debian\.org#http://archive.debian.org#g; /-updates/d' "$f"
done
echo 'Acquire::Check-Valid-Until "false";' > /etc/apt/apt.conf.d/99archive
case "$VERSION_CODENAME" in
  jessie|stretch) printf 'APT::Get::AllowUnauthenticated "true";\nAcquire::AllowInsecureRepositories "true";\n' >> /etc/apt/apt.conf.d/99archive ;;
esac
