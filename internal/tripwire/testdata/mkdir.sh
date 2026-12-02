#!/bin/sh
# incoda tripwire: refuse `mkdir` directly under a Windows drive root.
#
# Why: a Unix absolute path handed to a Windows tool can resolve against the
# current drive root. `mkdir -p /d/wt/x` then leaves `D:/d/wt/x`, and
# `/tmp/x` leaves `D:/tmp` or `C:/tmp`. Those directories outlive the job,
# shadow real paths, and belong to no project.
#
# First component policy. A path that would create a first component at a
# drive root is refused when that component is `tmp` (case-insensitive) or a
# single letter, unless the allow list names it. Refused with an empty list:
# /tmp, /TMP/x, /c, /c/Users, /d/wt/x, D:/tmp, D:/d/wt and a drive-root-
# relative tmp/x. Allowed: /usr/local/x, /home/me/x, /bin/x and D:/usr/x.
# Components below the first are not checked: they are reachable only
# through the first one.
#
# Path forms. Device and verbatim prefixes //?/, \\?\, \\.\ and //./ are
# stripped and the remainder is checked again, so //?/D:/tmp and
# \\.\D:\tmp refuse like D:/tmp. Three or more leading slashes collapse to
# one (///tmp/x is /tmp/x). Exactly two leading slashes whose first two
# components name a server and a share (//server/share) are a UNC path and
# pass.
#
# cwd. The shim resolves `pwd -P`. When that is a drive root (`/`, `/x`,
# `X:/` or `X:\`), the first-component policy also applies to relative
# operands, so tmp/x refuses and usr/x passes.
#
# Junctions. For the first directory the call would create, the shim resolves
# its parent with `readlink -f`. A parent that resolves to a drive root while
# the lexical parent is not already the root reached it through a junction
# and is refused. A parent that does not resolve, or a host without a usable
# readlink, also refuses: there is no lexical fallback.
#
# incoda writes mkdir.allow and mkdir.exec next to this file. A first
# component named in the allow list, one name per line, trimmed and compared
# case-insensitively, is not refused. Allowing tmp or a drive letter puts
# that name back at the drive root on purpose: the hazard follows the entry,
# and only a repository that accepts it should list the name. The infra
# manifest leaves the list empty. A missing or unreadable allow file refuses
# every call with exit 127, so a shim that was not materialised correctly
# cannot fall through. exec holds the absolute real mkdir; a missing exec
# file refuses with 127.
#

set -u
set -f

self=$0
case $self in
	*/*) ;;
	*) self=$(command -v "$self") || { echo "incoda tripwire: $0 not on PATH" >&2; exit 127; } ;;
esac
name=${self##*/}
dir=$(CDPATH= cd -- "$(dirname "$self")" && pwd -P) || exit 127
allow_file=$dir/$name.allow
exec_file=$dir/$name.exec

# The allow list no longer chooses what may be created, but its presence
# still proves incoda materialised this shim. Missing means refuse.
if [ ! -r "$allow_file" ]; then
	printf 'incoda tripwire: %s: allow list %s is missing or unreadable\n' "$name" "$allow_file" >&2
	exit 127
fi

# allowed COMPONENT: true when the allow list names COMPONENT. Entries are
# trimmed and compared case-insensitively; blank lines are ignored.
allowed() {
	[ -r "$allow_file" ] || return 1
	want=$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')
	while IFS= read -r entry || [ -n "$entry" ]; do
		entry=$(printf '%s\n' "$entry" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
		[ -n "$entry" ] || continue
		have=$(printf '%s' "$entry" | tr '[:upper:]' '[:lower:]')
		[ "$have" = "$want" ] && return 0
	done < "$allow_file"
	return 1
}

# bad_first COMPONENT: true when COMPONENT is refused at a drive root. The
# allow list wins over the lexical tmp/single-letter rule.
bad_first() {
	comp=$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')
	allowed "$comp" && return 1
	case $comp in
	tmp | ?) return 0 ;;
	esac
	return 1
}
# first_component REST: first component of REST after lexical . and ..
# normalization. An empty result means REST names the root itself.
first_component() {
	rest=$1
	first=
	depth=0
	old_ifs=$IFS
	IFS='/\'
	set -- $rest
	IFS=$old_ifs
	for c in "$@"; do
		case $c in
		'' | .) continue ;;
		..)
			if [ "$depth" -gt 0 ]; then
				depth=$((depth - 1))
				[ "$depth" -eq 0 ] && first=
			fi
			;;
		*)
			if [ "$depth" -eq 0 ]; then
				first=$c
			fi
			depth=$((depth + 1))
			;;
		esac
	done
	printf '%s\n' "$first"
}

# check PATH: set REFUSED and return 0 when PATH would create a directory
# directly under a drive root. Return 1 when the lexical checks pass; CHECKED
# is then the path after prefix normalisation and CHECK_UNC marks a UNC path.
check() {
	p=$1
	CHECK_UNC=
	CHECKED_FIRST=
	# Device and verbatim prefixes hide the real target. Strip every one
	# and re-check the remainder.
	while :; do
		stripped=
		for prefix in '//?/' '\\?\' '\\.\' '//./'; do
			case $p in
			"$prefix"*)
				p=${p#"$prefix"}
				stripped=1
				;;
			esac
		done
		[ -n "$stripped" ] || break
	done
	# Three or more leading slashes are one root slash, not a device path
	# and not a UNC share.
	case $p in
	'///'*)
		while :; do
			case $p in
			'//'*) p=${p#?} ;;
			*) break ;;
			esac
		done
		;;
	esac
	# Exactly two leading slashes with a server and a share are UNC and
	# cannot create a local directory under a drive root.
	case $p in
	'//'*)
		rest=${p#//}
		n=0
		old_ifs=$IFS
		IFS='/\'
		set -- $rest
		IFS=$old_ifs
		for c in "$@"; do
			[ -n "$c" ] && n=$((n + 1))
		done
		if [ "$n" -ge 2 ]; then
			CHECK_UNC=1
			CHECKED=$p
			return 1
		fi
		p=/$rest
		;;
	esac
	CHECKED=$p
	case $p in
	/)
		return 1
		;;
	/*)
		first=$(first_component "${p#/}")
		[ -n "$first" ] || return 1
		CHECKED_FIRST=$first
		if bad_first "$first"; then
			REFUSED=/$first
			return 0
		fi
		return 1
		;;
	\\*)
		first=$(first_component "${p#?}")
		[ -n "$first" ] || return 1
		CHECKED_FIRST=$first
		if bad_first "$first"; then
			REFUSED=/$first
			return 0
		fi
		return 1
		;;
	[A-Za-z]:)
		return 1
		;;
	[A-Za-z]:[\\/]*)
		drive=${p%%:*}
		rest=${p#??}
		# D:\\foo is D:\foo: strip every separator before the first
		# component.
		while :; do
			case $rest in
			[\\/]*) rest=${rest#?} ;;
			*) break ;;
			esac
		done
		first=$(first_component "$rest")
		[ -n "$first" ] || return 1
		CHECKED_FIRST=$first
		if bad_first "$first"; then
			REFUSED=$drive:/$first
			return 0
		fi
		return 1
		;;
	*)
		# Relative operand: only a drive-root cwd puts its first
		# component directly under a drive root.
		[ -n "$cwd_root" ] || return 1
		first=$(first_component "$p")
		[ -n "$first" ] || return 1
		CHECKED_FIRST=$first
		if bad_first "$first"; then
			REFUSED=/$first
			return 0
		fi
		return 1
		;;
	esac
}
# first_missing PATH: print the shallowest prefix of PATH that does not
# exist, i.e. the first directory the command would create. Print nothing
# when PATH already exists.
first_missing() {
	p=$1
	base=
	rooted=
	rest=$p
	case $p in
	[A-Za-z]:[\\/]*)
		base=${p%%:*}
		rooted=1
		rest=${p#??}
		while :; do
			case $rest in
			[\\/]*) rest=${rest#?} ;;
			*) break ;;
			esac
		done
		;;
	/*)
		rooted=1
		rest=${p#/}
		;;
	\\*)
		# A single leading backslash is root-relative on the current
		# drive; resolve it from the root for the junction walk.
		rooted=1
		rest=${p#?}
		;;
	esac
	prefix=
	old_ifs=$IFS
	IFS='/\'
	set -- $rest
	IFS=$old_ifs
	for c in "$@"; do
		case $c in
		'' | .) continue ;;
		..)
			if [ -n "$rooted" ]; then
				# The root's parent is itself; nothing to climb.
				[ -n "$prefix" ] && prefix=$prefix/..
			elif [ -n "$prefix" ]; then
				prefix=$prefix/..
			else
				prefix=..
			fi
			continue
			;;
		esac
		if [ -n "$rooted" ]; then
			if [ -z "$prefix" ]; then
				prefix=$base/$c
			else
				prefix=$prefix/$c
			fi
		elif [ -z "$prefix" ]; then
			prefix=$c
		else
			prefix=$prefix/$c
		fi
		if [ ! -e "$prefix" ] && [ ! -L "$prefix" ]; then
			printf '%s\n' "$prefix"
			return 0
		fi
	done
	return 0
}

# root_letter PATH: print the lowercased drive letter when PATH is a drive
# root (/x, X:, X:/ or X:\); print nothing for / or any deeper path.
root_letter() {
	case $1 in
	/[A-Za-z]) printf '%s\n' "${1#/}" | tr '[:upper:]' '[:lower:]' ;;
	[A-Za-z]: | [A-Za-z]:[\\/]) printf '%s\n' "${1%%:*}" | tr '[:upper:]' '[:lower:]' ;;
	esac
}

# junction_check PATH: return 1 when the first directory PATH would create
# has a lexical parent that is not a drive root but resolves to one, or when
# the parent cannot be resolved at all. Refusing an unresolved parent is the
# fail-closed rule: a missing readlink leaves no way to rule out a junction.
junction_check() {
	target=$1
	JUNCTION_PARENT=
	if [ -e "$target" ] || [ -L "$target" ]; then
		return 0
	fi
	missing=$(first_missing "$target")
	[ -n "$missing" ] || return 0
	parent=$(dirname "$missing")
	real=$(readlink -f "$parent" 2>/dev/null) || real=
	[ -n "$real" ] || return 1
	# A lexical drive root is already the first-component policy's ground.
	# Only a parent that is not the root itself, yet resolves to one, got
	# there through a junction.
	case $parent in
	. | / | /? | \\) return 0 ;;
	[A-Za-z]: | [A-Za-z]:[\\/]) return 0 ;;
	esac
	# An allow-listed single-letter first component opts into that drive's
	# root: the MSYS mount /c resolves to C:\ by construction. The letter
	# must match the root actually reached, so a junction to another drive
	# is still an escape.
	case $CHECKED_FIRST in
	[A-Za-z])
		first_lc=$(printf '%s' "$CHECKED_FIRST" | tr '[:upper:]' '[:lower:]')
		if allowed "$first_lc" && [ "$(root_letter "$real")" = "$first_lc" ]; then
			return 0
		fi
		;;
	esac
	case $real in
	/ | /[A-Za-z] | [A-Za-z]: | [A-Za-z]:[\\/])
		JUNCTION_PARENT=$real
		return 1
		;;
	esac
	return 0
}

# A drive-root cwd makes relative operands land under the drive root too.
cwd_root=
cwd=$(pwd -P 2>/dev/null) || cwd=
case $cwd in
/ | /[A-Za-z] | [A-Za-z]: | [A-Za-z]:[\\/]) cwd_root=1 ;;
esac

for arg in "$@"; do
	case $arg in
	-*) continue ;;
	esac
	if check "$arg"; then
		printf 'incoda tripwire: %s: refusing to create %s directly under a drive root (argument %s)\n' "$name" "$REFUSED" "$arg" >&2
		exit 1
	fi
	[ -n "$CHECK_UNC" ] && continue
	if ! junction_check "$CHECKED"; then
		if [ -n "$JUNCTION_PARENT" ]; then
			printf 'incoda tripwire: %s: refusing to create %s: its parent resolves to the drive root %s\n' "$name" "$arg" "$JUNCTION_PARENT" >&2
		else
			printf 'incoda tripwire: %s: refusing to create %s: its parent does not resolve\n' "$name" "$arg" >&2
		fi
		exit 1
	fi
done

# Hand off to the real command named by the manifest. The path is resolved by
# this shell, not by PATH, so the shim cannot find itself again.
real=
if [ -r "$exec_file" ]; then
	IFS= read -r real < "$exec_file" || [ -n "$real" ]
fi
case $real in
/* | [A-Za-z]:[\\/]*) ;;
"")
	printf 'incoda tripwire: %s: the manifest declares no exec target\n' "$name" >&2
	exit 127
	;;
*)
	printf 'incoda tripwire: %s: exec target %s must be an absolute path\n' "$name" "$real" >&2
	exit 127
	;;
esac
exec "$real" "$@"
