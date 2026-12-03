# MarkView PDF

MarkView PDFは、go_MarkViewの利用者が、設計書、手順書、API仕様などのGFM文書を、開発者に配布できるPDFに変換するWindowsアプリです。受け取った人がPDFだけで目的の見出しへ移動し、日本語を検索し、コードをコピーできることを目指します。

最初の開発対象候補は v0.1.0 の技術検証です。単一の文書からA4と縦長ページを含むPDFを生成し、ページ寸法、しおりと文書内リンクの移動先、テキストの再現性を実測して出力方式を選びます。[要求仕様とリリース計画](MarkViewPDF-Requirements.md#実装順序とリリース計画)

## 開発・利用環境

| 用途 | 環境 |
| --- | --- |
| アプリを開発する | Windows上でGo、Wails v2、WebView2 Runtimeを使用します。開発機では `go version`、`wails version`、`wails doctor` で導入状況を確認できます。 |
| MarkdownをPDFに変換する | 初版はgo_MarkViewが動作するWindows 11を想定します。端末のWebView2 Runtimeを利用し、追加セットアップなしで、読み込みから保存までオフラインで完了できることが要件です。 |
| 配布されたPDFを読む | PDFビューアで配布されたPDFを開きます。 |

## 開発を始める

このリポジトリのルートで、初回は次の順に各プロンプトを実行します。

1. [作業を開始する](docs/prompts/start.md)
2. [初回の開発環境を確認する](docs/prompts/prep.md)
3. [最初の要求を受け付ける](docs/prompts/00.md)

以降の工程と版ごとの確認項目は[開発プロンプト一覧](docs/prompts/README.md)を参照してください。
