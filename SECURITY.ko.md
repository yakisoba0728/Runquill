# 보안 정책

[English](SECURITY.md) · 한국어

## 지원하는 버전

보안 수정은 [최신 릴리스](https://github.com/yakisoba0728/Runquill/releases/latest)에만 적용합니다. 문제를 보고하기 전에 최신 릴리스로 업그레이드하고 문제가 그대로 재현되는지 확인해 주세요. 업그레이드 방법은 [운영 문서](docs/operations.ko.md)에 있습니다.

## 취약점 보고

취약점은 GitHub Security Advisories로 비공개 보고합니다. 저장소의 **Security** 탭에서 **Report a vulnerability**를 누르거나 [새 보안 권고](https://github.com/yakisoba0728/Runquill/security/advisories/new)를 바로 엽니다. 보안 문제는 공개 이슈, 토론, 풀 리퀘스트로 올리지 마세요.

Runquill 버전, 매니저와 러너의 배포 방식(Docker, 워커, K3s), 재현 단계, 영향을 함께 적어 주세요. 로그를 첨부하기 전에 App 개인 키, 웹훅 시크릿, 패널 토큰, 설정 링크 같은 자격 증명을 지웁니다.

보안 권고 안에서 답변하고 수정과 릴리스 일정을 함께 정합니다. 원하지 않으면 이름을 밝히지 않으며, 그 외에는 보안 권고에 보고자를 기재합니다.
