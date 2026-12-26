pipeline {

    agent any

    options {
        timestamps()
        disableConcurrentBuilds()
    }

    environment {
        IMAGE_NAME = 'thatavarthi403/medicine_reminder'
        NAMESPACE = 'medicine-reminder'
    }

    stages {

        stage('Checkout') {
            steps {
                git branch: 'main',
                    url: 'https://github.com/sailiash242403/medicine_reminder.git'
            }
        }

        stage('Go Dependencies') {
            steps {
                sh '''
                    go version
                    go mod download
                    go mod verify
                '''
            }
        }

        stage('Unit Tests and Coverage') {
            steps {
                sh '''
                    go test -v -coverprofile=coverage.out ./...
                    go tool cover -func=coverage.out
                '''
            }
        }

        stage('Go Vet') {
            steps {
                sh 'go vet ./...'
            }
        }

        stage('Trivy Filesystem Scan') {
            steps {
                sh '''
                    mkdir -p reports

                    echo "Scanning dependencies and configuration..."

                    trivy fs \
                      --scanners vuln,misconfig \
                      --exit-code 0 \
                      --format json \
                      --output reports/trivy-fs-report.json .

                    echo "Scanning source code for secrets..."

                    trivy fs \
                      --scanners secret \
                      --exit-code 0 \
                      --format table .
                '''
            }
        }

        stage('SonarQube Analysis') {
            steps {
                script {
                    def scannerHome = tool 'SonarScanner'

                    withSonarQubeEnv('SonarQube') {
                        sh "${scannerHome}/bin/sonar-scanner"
                    }
                }
            }
        }

        stage('Quality Gate') {
            steps {
                timeout(time: 5, unit: 'MINUTES') {
                    waitForQualityGate abortPipeline: true
                }
            }
        }

        stage('Docker Build') {
            steps {
                sh '''
                    docker build \
                      -t ${IMAGE_NAME}:${BUILD_NUMBER} \
                      -t ${IMAGE_NAME}:latest .
                '''
            }
        }

        stage('Trivy Docker Image Scan') {
            steps {
                sh '''
                    echo "Scanning Docker image for HIGH and CRITICAL vulnerabilities..."

                    trivy image \
                      --scanners vuln \
                      --severity HIGH,CRITICAL \
                      --exit-code 1 \
                      --format json \
                      --output reports/trivy-image-report.json \
                      ${IMAGE_NAME}:${BUILD_NUMBER}
                '''
            }
        }

        stage('Docker Push') {
            steps {
                withCredentials([
                    usernamePassword(
                        credentialsId: 'dockerhub-creds',
                        usernameVariable: 'DOCKER_USER',
                        passwordVariable: 'DOCKER_TOKEN'
                    )
                ]) {
                    sh '''
                        set +x

                        echo "$DOCKER_TOKEN" | docker login \
                          -u "$DOCKER_USER" --password-stdin

                        docker push ${IMAGE_NAME}:${BUILD_NUMBER}
                        docker push ${IMAGE_NAME}:latest

                        docker logout
                    '''
                }
            }
        }

        stage('Deploy to Kubernetes') {
            steps {
                withCredentials([
                    file(
                        credentialsId: 'kubeconfig',
                        variable: 'KUBECONFIG'
                    )
                ]) {
                    sh '''
                        set -e

                        echo "Deploying Medicine Reminder..."

                        kubectl apply -f k8s/medicine-reminder.yaml

                        kubectl set image deployment/medicine-reminder \
                          medicine-reminder=${IMAGE_NAME}:${BUILD_NUMBER} \
                          -n ${NAMESPACE}

                        kubectl rollout status deployment/medicine-reminder \
                          -n ${NAMESPACE} \
                          --timeout=180s

                        echo "Checking application pods..."

                        kubectl get pods -n ${NAMESPACE}

                        echo "Checking Kubernetes services..."

                        kubectl get svc -n ${NAMESPACE}

                        echo "Deployment completed successfully."
                    '''
                }
            }
        }
    }

    post {

        always {
            archiveArtifacts artifacts: 'reports/*.json',
                             allowEmptyArchive: true
        }

        success {
            echo 'Medicine Reminder CI/CD pipeline completed successfully!'
        }

        failure {
            echo 'Pipeline failed. Check the stage logs.'
        }
    }
}
