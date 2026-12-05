# kadocomi2mixi2

カドコミ（comic-walker.com）でフォローしている作品に新しい話が公開されたら、mixi2 に投稿します。
GitHub Actions で 1 時間ごとに動きます。

## 動き

1. カドコミにログインして、フォロー中の作品の一覧を取得
2. 作品ごとに最新話を確認し、`state.json` に記録した話と比べる
3. 新しい話があれば、mixi2 の Application API（`CreatePost`）で投稿
   ```
   【更新】作品名
   第62話
   https://comic-walker.com/detail/KC_xxxxxx_S/episodes/KC_xxxx_E
   ```
4. `state.json` をリポジトリにコミット

- 初回実行時と、新しくフォローした作品は記録だけして投稿しません（過去の話をまとめて投稿しないため）。
- 投稿に失敗した作品は記録を更新しないので、次の実行でもう一度投稿を試みます。

## セットアップ

1. このディレクトリを **private** リポジトリとして GitHub に push する（`state.json` にフォロー中の作品が書かれるため）
2. Settings → Secrets and variables → Actions に次を登録する

   | Secret | 内容 |
   |---|---|
   | `KADOCOMI_EMAIL` / `KADOCOMI_PASSWORD` | カドコミのログイン情報 |
   | `MIXI2_CLIENT_ID` / `MIXI2_CLIENT_SECRET` | mixi2 アプリの認証情報 |
   | `MIXI2_TOKEN_URL` / `MIXI2_API_ADDRESS` | mixi2 Developer Platform に表示されている値 |
   | `MIXI2_AUTH_KEY` | （任意）必要な場合のみ |

3. Actions → kadocomi-to-mixi2 → Run workflow を `dry_run` にチェックを入れたまま実行し、ログインとフォロー一覧の取得がうまくいくか確認する
4. 問題なければ、`dry_run` のチェックを外してもう一度実行する（初回の記録が `state.json` に保存されます）。以降は毎時自動で動きます。

## ローカルで実行する場合

```sh
export KADOCOMI_EMAIL=... KADOCOMI_PASSWORD=... MIXI2_CLIENT_ID=... # 他も同様
DRY_RUN=1 go run .
```
