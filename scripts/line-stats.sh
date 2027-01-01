#!/usr/bin/env bash
set -euo pipefail

# 用法: scripts/line-stats.sh [base_ref] [head_ref]
# 说明:
#   - 对比基准 base_ref 默认取 HEAD~1，目标 head_ref 默认取 HEAD。
#   - 若在 GitHub Actions 环境设置了 GITHUB_STEP_SUMMARY，则同时追加写入该文件与标准输出；
#     本地未设置时仅打印到标准输出。
#   - 仅做统计与展示，不设置失败阈值。

EMPTY_TREE="4b825dc642cb6eb9a060e54bf8d69288fbee4904"

repo_root="$(git rev-parse --show-toplevel)"
cd "${repo_root}"

base_input="${1:-HEAD~1}"
head_ref="${2:-HEAD}"

if [ "${base_input}" = "${EMPTY_TREE}" ]; then
  diff_base="${EMPTY_TREE}"
else
  if merge_base="$(git merge-base "${base_input}" "${head_ref}" 2>/dev/null)" && [ -n "${merge_base}" ]; then
    diff_base="${merge_base}"
  else
    diff_base="${base_input}"
  fi
fi

if [ "${diff_base}" = "${EMPTY_TREE}" ]; then
  base_label="空树"
else
  base_label="$(git rev-parse --short "${diff_base}" 2>/dev/null || printf '%s' "${diff_base}")"
fi
head_label="$(git rev-parse --short "${head_ref}" 2>/dev/null || printf '%s' "${head_ref}")"

# 从 go.work 读取模块列表（兼容单行 use ./mod 与多行 use (...) 语法）
modules_csv=""
if [ -f "go.work" ]; then
  modules_csv="$(
    awk '
      function emit(raw,    m) {
        m = raw
        gsub(/^["`]+|["`]+$/, "", m)
        sub(/^\.\//, "", m)
        sub(/\/+$/, "", m)
        if (m == "" || m == ".") return
        if (seen[m]++) return
        out = (out == "" ? m : out "," m)
      }
      {
        line = $0
        sub(/\/\/.*$/, "", line)
        sub(/^[ \t]+/, "", line)
        sub(/[ \t]+$/, "", line)
        if (line == "") next

        if (in_use) {
          if (line ~ /^\)/) {
            in_use = 0
            next
          }
          emit(line)
          next
        }

        if (line ~ /^use[ \t]+\($/) {
          in_use = 1
          next
        }
        if (line ~ /^use[ \t]+/) {
          rest = line
          sub(/^use[ \t]+/, "", rest)
          if (rest ~ /^\(/) {
            sub(/^\([ \t]*/, "", rest)
            if (rest ~ /\)$/) {
              sub(/[ \t]*\)$/, "", rest)
              if (rest != "") emit(rest)
            } else {
              in_use = 1
              if (rest != "") emit(rest)
            }
          } else {
            emit(rest)
          }
        }
      }
      END { print out }
    ' go.work
  )"
fi

if [ -z "${modules_csv}" ]; then
  modules_csv="contract,botcore,secret,telegram,irc,hbot"
fi

report="$(
  git -c core.quotepath=false diff --numstat "${diff_base}" "${head_ref}" | awk -F '\t' -v modules_csv="${modules_csv}" -v base_label="${base_label}" -v head_label="${head_label}" '
    function trim_leading_slash(s) {
      while (substr(s, 1, 1) == "/") {
        s = substr(s, 2)
      }
      return s
    }

    function normalize_path(p,    open_idx, close_idx, prefix, inner, suffix, arrow_idx, new_part, res) {
      open_idx = index(p, "{")
      close_idx = index(p, "}")
      if (open_idx > 0 && close_idx > open_idx) {
        prefix = substr(p, 1, open_idx - 1)
        inner = substr(p, open_idx + 1, close_idx - open_idx - 1)
        suffix = substr(p, close_idx + 1)
        arrow_idx = index(inner, " => ")
        if (arrow_idx > 0) {
          new_part = substr(inner, arrow_idx + 4)
          res = prefix new_part suffix
          gsub(/\/\/+/, "/", res)
          return trim_leading_slash(res)
        }
      }
      arrow_idx = index(p, " => ")
      if (arrow_idx > 0) {
        res = substr(p, arrow_idx + 4)
        gsub(/\/\/+/, "/", res)
        return trim_leading_slash(res)
      }
      return trim_leading_slash(p)
    }

    function basename_of(p,    i, ch) {
      for (i = length(p); i >= 1; i--) {
        ch = substr(p, i, 1)
        if (ch == "/") {
          return substr(p, i + 1)
        }
      }
      return p
    }

    function dirname_of(p,    i, ch) {
      for (i = length(p); i >= 1; i--) {
        ch = substr(p, i, 1)
        if (ch == "/") {
          return substr(p, 1, i - 1)
        }
      }
      return "."
    }

    function fmt(a, d) {
      return sprintf("+%d / -%d", a + 0, d + 0)
    }

    BEGIN {
      root_label = "根目录"
      n_mod = split(modules_csv, raw_mods, ",")
      mod_count = 0
      for (i = 1; i <= n_mod; i++) {
        m = raw_mods[i]
        if (m == "") continue
        mod_count++
        mod_list[mod_count] = m
        is_mod[m] = 1
      }
      mod_count++
      mod_list[mod_count] = root_label
    }

    NF >= 3 {
      # 跳过二进制文件变更
      if ($1 == "-" || $2 == "-") next

      add = $1 + 0
      del = $2 + 0
      if (add == 0 && del == 0) next

      path = normalize_path($3)
      if (path == "") next

      fname = basename_of(path)
      dir = dirname_of(path)

      slash_idx = index(path, "/")
      if (slash_idx > 0) {
        top = substr(path, 1, slash_idx - 1)
      } else {
        top = ""
      }

      if (top != "" && is_mod[top]) {
        mod = top
        in_go_mod = 1
      } else {
        mod = root_label
        in_go_mod = 0
      }

      # 分类规则优先级：测试 > 文档 > 业务 > 其它
      if (fname ~ /_test\.go$/ || path ~ /^tests\// || index(path, "/tests/") > 0) {
        cat = "test"
      } else if (fname ~ /\.md$/ || fname == "doc.go") {
        cat = "doc"
      } else if (fname ~ /\.go$/) {
        cat = "biz"
      } else {
        cat = "other"
      }

      mod_add[mod, cat] += add
      mod_del[mod, cat] += del
      tot_add[cat] += add
      tot_del[cat] += del

      if (in_go_mod && (cat == "biz" || cat == "test" || cat == "doc")) {
        if (!dir_seen[dir]++) {
          dir_count++
          dir_list[dir_count] = dir
        }
        dir_add[dir, cat] += add
        dir_del[dir, cat] += del
      }
    }

    END {
      print "## 代码变更行数统计"
      print ""
      printf "对比基准：`%s..%s`\n", base_label, head_label
      print ""
      print "### 按模块统计"
      print ""
      print "| 模块 | 业务 | 测试 | 文档 | 其它 | 合计 |"
      print "| :--- | ---: | ---: | ---: | ---: | ---: |"

      for (i = 1; i <= mod_count; i++) {
        m = mod_list[i]
        row_add = mod_add[m, "biz"] + mod_add[m, "test"] + mod_add[m, "doc"] + mod_add[m, "other"]
        row_del = mod_del[m, "biz"] + mod_del[m, "test"] + mod_del[m, "doc"] + mod_del[m, "other"]
        printf "| %s | %s | %s | %s | %s | %s |\n",
          m,
          fmt(mod_add[m, "biz"], mod_del[m, "biz"]),
          fmt(mod_add[m, "test"], mod_del[m, "test"]),
          fmt(mod_add[m, "doc"], mod_del[m, "doc"]),
          fmt(mod_add[m, "other"], mod_del[m, "other"]),
          fmt(row_add, row_del)
      }

      grand_add = tot_add["biz"] + tot_add["test"] + tot_add["doc"] + tot_add["other"]
      grand_del = tot_del["biz"] + tot_del["test"] + tot_del["doc"] + tot_del["other"]
      printf "| **合计** | **%s** | **%s** | **%s** | **%s** | **%s** |\n",
        fmt(tot_add["biz"], tot_del["biz"]),
        fmt(tot_add["test"], tot_del["test"]),
        fmt(tot_add["doc"], tot_del["doc"]),
        fmt(tot_add["other"], tot_del["other"]),
        fmt(grand_add, grand_del)

      print ""
      print "### 按 Go 包目录统计"
      print ""
      if (dir_count == 0) {
        print "本次变更无 Go 包目录（业务/测试/文档）改动。"
      } else {
        # 使用插入排序保持 POSIX awk 兼容（不依赖 gawk 的 asort）
        for (i = 2; i <= dir_count; i++) {
          key = dir_list[i]
          j = i - 1
          while (j >= 1 && dir_list[j] > key) {
            dir_list[j + 1] = dir_list[j]
            j--
          }
          dir_list[j + 1] = key
        }

        print "| 包目录 | 业务 | 测试 | 文档 | 合计 |"
        print "| :--- | ---: | ---: | ---: | ---: |"
        for (i = 1; i <= dir_count; i++) {
          d = dir_list[i]
          d_add = dir_add[d, "biz"] + dir_add[d, "test"] + dir_add[d, "doc"]
          d_del = dir_del[d, "biz"] + dir_del[d, "test"] + dir_del[d, "doc"]
          printf "| %s | %s | %s | %s | %s |\n",
            d,
            fmt(dir_add[d, "biz"], dir_del[d, "biz"]),
            fmt(dir_add[d, "test"], dir_del[d, "test"]),
            fmt(dir_add[d, "doc"], dir_del[d, "doc"]),
            fmt(d_add, d_del)
        }
      }
    }
  '
)"

printf '%s\n' "${report}"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  printf '%s\n' "${report}" >> "${GITHUB_STEP_SUMMARY}"
fi
